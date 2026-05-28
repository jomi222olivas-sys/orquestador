package cluster

// store.go — Estado distribuido del cluster
//
// El Store es la "base de datos" del cluster: guarda el estado de todos los
// nodos y contenedores. A diferencia de una base de datos normal, sus
// actualizaciones pasan por el log de Raft para garantizar consistencia.
//
// FLUJO DE UNA OPERACIÓN:
//
//   Cliente → Master HTTP API → Store.ApplyCommand()
//                                    ↓
//                              Raft.Submit(cmd)  ← añade al log
//                                    ↓
//                           Replicación a followers
//                                    ↓
//                              Mayoría confirma
//                                    ↓
//                           Store.apply(cmd)  ← aplica al estado
//                                    ↓
//                             Responde al cliente
//
// El Store escucha el canal ApplyCh de Raft. Cuando Raft confirma una
// entrada, el Store la aplica a su mapa de nodos y contenedores.

import (
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"orquestador/internal/raft"
	"orquestador/internal/types"
)

// CommandType define los tipos de operaciones que el cluster puede realizar.
type CommandType string

const (
	CmdRegisterNode    CommandType = "register_node"
	CmdUpdateNode      CommandType = "update_node"
	CmdRemoveNode      CommandType = "remove_node"
	CmdScheduleContainer CommandType = "schedule_container"
	CmdUpdateContainer CommandType = "update_container"
	CmdRemoveContainer CommandType = "remove_container"
)

// Command es una operación que se aplica a través del log de Raft.
type Command struct {
	Type      CommandType `json:"type"`
	NodeID    string      `json:"node_id,omitempty"`
	Container *types.Container `json:"container,omitempty"`
	Node      *types.Node   `json:"node,omitempty"`
}

// Store mantiene el estado del cluster de forma consistente.
type Store struct {
	mu         sync.RWMutex
	nodes      map[string]*types.Node      // nodeID → Node
	containers map[string]*types.Container // containerID → Container

	raftNode  *raft.Node
	scheduler *Scheduler

	// Mapa de operaciones pendientes: logIndex → canal de respuesta
	// Permite que las solicitudes HTTP esperen a que su comando sea aplicado.
	pending   map[int64]chan error
	pendingMu sync.Mutex
}

// NewStore crea un Store que usa el nodo Raft dado para consenso.
func NewStore(raftNode *raft.Node, scheduler *Scheduler) *Store {
	s := &Store{
		nodes:      make(map[string]*types.Node),
		containers: make(map[string]*types.Container),
		raftNode:   raftNode,
		scheduler:  scheduler,
		pending:    make(map[int64]chan error),
	}

	// Iniciar el loop que aplica entradas committadas del log de Raft
	go s.applyLoop()

	return s
}

// applyLoop escucha el canal ApplyCh de Raft y aplica los comandos
// committados al estado del cluster.
func (s *Store) applyLoop() {
	for msg := range s.raftNode.ApplyCh {
		// Los comandos del Raft log vienen como interface{},
		// los deserializamos según el tipo
		cmd, ok := parseCommand(msg.Command)
		if !ok {
			log.Printf("[Store] Advertencia: no se pudo parsear comando en índice %d", msg.Index)
			continue
		}

		s.apply(cmd)

		// Notificar a los clientes HTTP que estaban esperando este índice
		s.pendingMu.Lock()
		if ch, ok := s.pending[msg.Index]; ok {
			ch <- nil
			delete(s.pending, msg.Index)
		}
		s.pendingMu.Unlock()
	}
}

// apply aplica un comando al estado local.
// Debe llamarse solo desde applyLoop (secuencialmente, sin locks externos).
func (s *Store) apply(cmd *Command) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch cmd.Type {
	case CmdRegisterNode:
		if cmd.Node != nil {
			s.nodes[cmd.Node.ID] = cmd.Node
			s.scheduler.RegisterNode(cmd.Node)
			log.Printf("[Store] Nodo registrado: %s", cmd.Node.ID)
		}

	case CmdUpdateNode:
		if node, ok := s.nodes[cmd.NodeID]; ok {
			if cmd.Node != nil {
				node.AvailableMemory = cmd.Node.AvailableMemory
				node.Containers = cmd.Node.Containers
				node.LastHeartbeat = cmd.Node.LastHeartbeat
				node.Status = cmd.Node.Status
				s.scheduler.UpdateNode(node.ID, node.AvailableMemory, node.Containers)
			}
		}

	case CmdRemoveNode:
		delete(s.nodes, cmd.NodeID)
		s.scheduler.RemoveNode(cmd.NodeID)
		log.Printf("[Store] Nodo eliminado: %s", cmd.NodeID)

	case CmdScheduleContainer:
		if cmd.Container != nil {
			s.containers[cmd.Container.ID] = cmd.Container
			// Actualizar la lista de contenedores del nodo
			if node, ok := s.nodes[cmd.Container.NodeID]; ok {
				node.Containers = append(node.Containers, cmd.Container.ID)
				node.AvailableMemory -= cmd.Container.Memory
			}
			log.Printf("[Store] Contenedor programado: %s en nodo %s", cmd.Container.ID, cmd.Container.NodeID)
		}

	case CmdUpdateContainer:
		if cmd.Container != nil {
			if existing, ok := s.containers[cmd.Container.ID]; ok {
				existing.Status = cmd.Container.Status
			}
		}

	case CmdRemoveContainer:
		if c, ok := s.containers[cmd.NodeID]; ok {
			// Devolver la memoria al nodo
			if node, ok := s.nodes[c.NodeID]; ok {
				node.AvailableMemory += c.Memory
				// Eliminar de la lista de contenedores del nodo
				filtered := make([]string, 0, len(node.Containers))
				for _, id := range node.Containers {
					if id != cmd.NodeID {
						filtered = append(filtered, id)
					}
				}
				node.Containers = filtered
			}
		}
		delete(s.containers, cmd.NodeID)
	}
}

// --- Operaciones de escritura (pasan por Raft) ---

// RegisterNode añade un nodo al cluster a través del log de Raft.
func (s *Store) RegisterNode(node *types.Node) error {
	return s.submitAndWait(&Command{
		Type: CmdRegisterNode,
		Node: node,
	})
}

// UpdateNodeHeartbeat actualiza el estado de un nodo tras recibir su heartbeat.
func (s *Store) UpdateNodeHeartbeat(nodeID string, availMem int64, containers []string) error {
	return s.submitAndWait(&Command{
		Type:   CmdUpdateNode,
		NodeID: nodeID,
		Node: &types.Node{
			AvailableMemory: availMem,
			Containers:      containers,
			LastHeartbeat:   time.Now(),
			Status:          types.NodeStatusHealthy,
		},
	})
}

// MarkNodeDegraded marca un nodo como degraded en el estado local del cluster.
func (s *Store) MarkNodeDegraded(nodeID string) error {
	s.mu.Lock()
	if node, ok := s.nodes[nodeID]; ok {
		node.Status = types.NodeStatusDegraded
	}
	s.mu.Unlock()
	return nil
}

// MarkNodeDead marca un nodo como muerto en el estado del cluster.
func (s *Store) MarkNodeDead(nodeID string) error {
	s.mu.Lock()
	if node, ok := s.nodes[nodeID]; ok {
		node.Status = types.NodeStatusDead
	}
	s.mu.Unlock()
	return nil // operación local (no pasa por Raft para ser más rápida)
}

// AddContainer registra un contenedor programado en el cluster.
func (s *Store) AddContainer(c *types.Container) error {
	return s.submitAndWait(&Command{
		Type:      CmdScheduleContainer,
		Container: c,
	})
}

// RemoveContainer elimina un contenedor del estado del cluster.
func (s *Store) RemoveContainer(containerID string) error {
	return s.submitAndWait(&Command{
		Type:   CmdRemoveContainer,
		NodeID: containerID, // reutilizamos NodeID para el ID del contenedor
	})
}

// submitAndWait envía un comando a Raft y espera a que sea applied.
func (s *Store) submitAndWait(cmd *Command) error {
	idx, _, ok := s.raftNode.Submit(cmd)
	if !ok {
		return fmt.Errorf("este nodo no es el líder de Raft")
	}

	// Registrar un canal de espera para este índice
	ch := make(chan error, 1)
	s.pendingMu.Lock()
	s.pending[idx] = ch
	s.pendingMu.Unlock()

	// Esperar a que se aplique o que expire el timeout
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		s.pendingMu.Lock()
		delete(s.pending, idx)
		s.pendingMu.Unlock()
		return fmt.Errorf("timeout esperando que Raft aplique el comando (índice %d)", idx)
	}
}

// --- Operaciones de lectura (locales, no pasan por Raft) ---

// GetNode devuelve un nodo por ID.
func (s *Store) GetNode(id string) (*types.Node, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.nodes[id]
	return n, ok
}

// GetAllNodes devuelve todos los nodos del cluster.
func (s *Store) GetAllNodes() []*types.Node {
	s.mu.RLock()
	defer s.mu.RUnlock()

	nodes := make([]*types.Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		// Copiar para evitar mutación externa
		copy := *n
		nodes = append(nodes, &copy)
	}
	return nodes
}

// GetAllContainers devuelve todos los contenedores del cluster.
func (s *Store) GetAllContainers() []*types.Container {
	s.mu.RLock()
	defer s.mu.RUnlock()

	containers := make([]*types.Container, 0, len(s.containers))
	for _, c := range s.containers {
		copy := *c
		containers = append(containers, &copy)
	}
	return containers
}

// UpdateContainerStatus actualiza el estado de un contenedor en el store local.
// No pasa por Raft (operación local para reflejo rápido de estado de ejecución).
func (s *Store) UpdateContainerStatus(containerID string, status types.ContainerStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.containers[containerID]; ok {
		c.Status = status
	}
}

// GetContainersByNode devuelve los contenedores asignados a un nodo específico.
func (s *Store) GetContainersByNode(nodeID string) []*types.Container {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var result []*types.Container
	for _, c := range s.containers {
		if c.NodeID == nodeID {
			copy := *c
			result = append(result, &copy)
		}
	}
	return result
}

// parseCommand convierte un interface{} del log de Raft en un *Command.
// El comando puede llegar como *Command (líder, sin JSON) o como
// map[string]interface{} (follower, tras la serialización JSON de AppendEntries).
func parseCommand(raw interface{}) (*Command, bool) {
	if cmd, ok := raw.(*Command); ok {
		return cmd, true
	}

	// Tras pasar por JSON (AppendEntries a followers), llega como map.
	// Re-serializamos a JSON y deserializamos al tipo correcto para
	// recuperar todos los campos (Node, Container, NodeID, etc.).
	if m, ok := raw.(map[string]interface{}); ok {
		data, err := json.Marshal(m)
		if err != nil {
			return nil, false
		}
		var cmd Command
		if err := json.Unmarshal(data, &cmd); err != nil {
			return nil, false
		}
		return &cmd, true
	}

	return nil, false
}
