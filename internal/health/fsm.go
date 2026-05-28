package health

// fsm.go — Máquina de Estado Finito de los Nodos
//
// Una FSM (Finite State Machine) describe un sistema que puede estar en
// exactamente uno de N estados, y que transiciona entre ellos en respuesta
// a eventos concretos.
//
// ¿POR QUÉ UNA FSM PARA LOS NODOS?
//   Los nodos no "mueren" instantáneamente. Primero dejan de responder,
//   luego quizás vuelven a responder (falso positivo), y finalmente son
//   declarados muertos. Una FSM captura estas transiciones de forma explícita
//   y auditabl, evitando la lógica condicional esparcida por el código.
//
// ESTADOS Y TRANSICIONES:
//
//   ┌─────────┐  heartbeat recibido  ┌──────────┐
//   │         │◄─────────────────────│          │
//   │ HEALTHY │                      │ DEGRADED │
//   │         │─────────────────────►│          │
//   └─────────┘  N heartbeats        └──────────┘
//                perdidos                  │
//                                   M heartbeats
//                                   adicionales
//                                   perdidos
//                                          │
//                                          ▼
//                                    ┌──────────┐
//                                    │   DEAD   │
//                                    └──────────┘
//                                          │
//                                  (nunca se recupera
//                                   automáticamente)
//
// UMBRALES:
//   - 3 heartbeats perdidos → HEALTHY → DEGRADED
//   - 3 heartbeats adicionales → DEGRADED → DEAD
//   - 1 heartbeat recibido → DEGRADED → HEALTHY

import (
	"fmt"
	"log"
	"sync"
	"time"

	"orquestador/internal/types"
)

// NodeFSM gestiona las transiciones de estado de un nodo individual.
type NodeFSM struct {
	mu sync.Mutex

	nodeID string
	state  types.NodeStatus

	// Contadores de fallos consecutivos
	missedHeartbeats int

	// Timestamp del último heartbeat recibido
	lastHeartbeat time.Time

	// Callbacks que se invocan cuando el nodo cambia de estado
	onDegraded func(nodeID string)
	onDead     func(nodeID string)
	onRecovered func(nodeID string)
}

// Umbrales de la FSM
// Con HeartbeatInterval=5s y checkInterval=5s:
//   DEGRADED a los ~10s (2 checks fallidos)
//   DEAD a los ~15s (3 checks fallidos) → reschedule triggers
const (
	missedToDegrade = 2 // heartbeats perdidos para pasar a DEGRADED
	missedToDead    = 3 // heartbeats perdidos para pasar a DEAD
)

// NewNodeFSM crea una nueva FSM para un nodo.
func NewNodeFSM(nodeID string) *NodeFSM {
	return &NodeFSM{
		nodeID:        nodeID,
		state:         types.NodeStatusHealthy,
		lastHeartbeat: time.Now(),
	}
}

// OnDegraded registra el callback invocado cuando el nodo entra en estado DEGRADED.
func (f *NodeFSM) OnDegraded(fn func(nodeID string)) { f.onDegraded = fn }

// OnDead registra el callback invocado cuando el nodo entra en estado DEAD.
func (f *NodeFSM) OnDead(fn func(nodeID string)) { f.onDead = fn }

// OnRecovered registra el callback invocado cuando el nodo vuelve a HEALTHY.
func (f *NodeFSM) OnRecovered(fn func(nodeID string)) { f.onRecovered = fn }

// RecordHeartbeat registra que se recibió un heartbeat del nodo.
// Puede provocar una transición de DEGRADED → HEALTHY.
func (f *NodeFSM) RecordHeartbeat() {
	f.mu.Lock()
	defer f.mu.Unlock()

	previousState := f.state
	f.lastHeartbeat = time.Now()
	f.missedHeartbeats = 0

	if previousState == types.NodeStatusDegraded {
		f.transition(types.NodeStatusHealthy, "heartbeat recibido")
		if f.onRecovered != nil {
			go f.onRecovered(f.nodeID) // callback asíncrono para no bloquear
		}
	}
}

// RecordMissedHeartbeat registra que se perdió un heartbeat del nodo.
// Puede provocar transiciones HEALTHY→DEGRADED o DEGRADED→DEAD.
func (f *NodeFSM) RecordMissedHeartbeat() {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.state == types.NodeStatusDead {
		return // un nodo muerto ya no cambia de estado
	}

	f.missedHeartbeats++

	switch {
	case f.missedHeartbeats >= missedToDead && f.state != types.NodeStatusDead:
		f.transition(types.NodeStatusDead, fmt.Sprintf("%d heartbeats perdidos", f.missedHeartbeats))
		if f.onDead != nil {
			go f.onDead(f.nodeID)
		}

	case f.missedHeartbeats >= missedToDegrade && f.state == types.NodeStatusHealthy:
		f.transition(types.NodeStatusDegraded, fmt.Sprintf("%d heartbeats perdidos", f.missedHeartbeats))
		if f.onDegraded != nil {
			go f.onDegraded(f.nodeID)
		}
	}
}

// State devuelve el estado actual del nodo.
func (f *NodeFSM) State() types.NodeStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// LastHeartbeat devuelve el timestamp del último heartbeat recibido.
func (f *NodeFSM) LastHeartbeat() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastHeartbeat
}

// transition realiza el cambio de estado y lo registra en el log.
func (f *NodeFSM) transition(newState types.NodeStatus, reason string) {
	log.Printf("[FSM %s] %s → %s (motivo: %s)",
		f.nodeID, f.state, newState, reason)
	f.state = newState
}
