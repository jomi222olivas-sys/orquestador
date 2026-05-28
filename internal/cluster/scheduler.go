package cluster

// scheduler.go — Planificador de contenedores
//
// El scheduler decide EN QUÉ nodo ejecutar cada contenedor.
// Es el equivalente del kube-scheduler de Kubernetes.
//
// ESTRATEGIA: Best-fit por memoria disponible
//   Cuando hay que colocar un contenedor que necesita 512 MB, elegimos
//   el nodo que tenga MENOS memoria libre pero aun así suficiente.
//   Esto "empaqueta" los contenedores en pocos nodos, dejando otros
//   completamente libres para contenedores grandes.
//
// ALTERNATIVAS (para explorar):
//   - Least-fit: elegir el nodo con MÁS memoria libre (distribuye carga)
//   - Round-robin: rotar entre nodos (simple pero ignora recursos)
//   - Binpack: optimización NP-hard para minimizar nodos usados
//   - Affinity/Anti-affinity: reglas para co-ubicar o separar contenedores

import (
	"fmt"
	"sort"
	"sync"

	"orquestador/internal/types"
)

// Scheduler asigna contenedores a nodos basándose en recursos disponibles.
type Scheduler struct {
	mu    sync.RWMutex
	nodes map[string]*types.Node // nodeID → Node
}

// NewScheduler crea un nuevo scheduler.
func NewScheduler() *Scheduler {
	return &Scheduler{
		nodes: make(map[string]*types.Node),
	}
}

// RegisterNode añade o actualiza un nodo en el scheduler.
func (s *Scheduler) RegisterNode(node *types.Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nodes[node.ID] = node
}

// UpdateNode actualiza el estado de un nodo existente.
func (s *Scheduler) UpdateNode(nodeID string, availableMem int64, containers []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if node, ok := s.nodes[nodeID]; ok {
		node.AvailableMemory = availableMem
		node.Containers = containers
	}
}

// RemoveNode elimina un nodo del scheduler.
func (s *Scheduler) RemoveNode(nodeID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.nodes, nodeID)
}

// Schedule elige el mejor nodo para ejecutar un contenedor con los
// requisitos de recursos dados.
//
// Returns: nodeID del nodo elegido, o error si ningún nodo puede aceptar
// el contenedor.
func (s *Scheduler) Schedule(req *types.ScheduleRequest) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Filtrar nodos que pueden aceptar el contenedor
	var candidates []*types.Node
	for _, node := range s.nodes {
		if node.Status != types.NodeStatusHealthy {
			continue // solo considerar nodos sanos
		}
		if node.AvailableMemory >= req.Memory {
			candidates = append(candidates, node)
		}
	}

	if len(candidates) == 0 {
		return "", fmt.Errorf("no hay nodos con suficiente memoria disponible (necesario: %d MB, disponible en cluster: %s)",
			req.Memory/(1024*1024), s.clusterMemorySummary())
	}

	// Estrategia Best-fit: elegir el nodo con MENOS memoria libre pero suficiente.
	// Ordena de menor a mayor memoria disponible.
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].AvailableMemory < candidates[j].AvailableMemory
	})

	chosen := candidates[0]
	return chosen.ID, nil
}

// ScheduleMultiple planifica múltiples réplicas del mismo contenedor,
// distribuyéndolas en nodos diferentes cuando es posible.
func (s *Scheduler) ScheduleMultiple(req *types.ScheduleRequest) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Construir copia local del estado de memoria disponible para simular
	// la colocación de cada réplica antes de confirmar
	available := make(map[string]int64)
	var candidates []*types.Node

	for _, node := range s.nodes {
		if node.Status == types.NodeStatusHealthy {
			available[node.ID] = node.AvailableMemory
			candidates = append(candidates, node)
		}
	}

	result := make([]string, 0, req.Replicas)

	for i := 0; i < req.Replicas; i++ {
		// Filtrar candidatos con suficiente memoria
		var viable []*types.Node
		for _, node := range candidates {
			if available[node.ID] >= req.Memory {
				viable = append(viable, node)
			}
		}

		if len(viable) == 0 {
			return result, fmt.Errorf("solo se pudieron programar %d de %d réplicas (memoria insuficiente)", i, req.Replicas)
		}

		// Best-fit entre los viables
		sort.Slice(viable, func(a, b int) bool {
			return available[viable[a].ID] < available[viable[b].ID]
		})

		chosen := viable[0]
		result = append(result, chosen.ID)

		// Actualizar la memoria disponible simulada para la siguiente réplica
		available[chosen.ID] -= req.Memory
	}

	return result, nil
}

// GetNodes devuelve todos los nodos conocidos por el scheduler.
func (s *Scheduler) GetNodes() []*types.Node {
	s.mu.RLock()
	defer s.mu.RUnlock()

	nodes := make([]*types.Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		nodes = append(nodes, n)
	}
	return nodes
}

// clusterMemorySummary genera un resumen del estado de memoria (para mensajes de error).
func (s *Scheduler) clusterMemorySummary() string {
	total := int64(0)
	for _, node := range s.nodes {
		if node.Status == types.NodeStatusHealthy {
			total += node.AvailableMemory
		}
	}
	return fmt.Sprintf("%d MB total en nodos sanos", total/(1024*1024))
}
