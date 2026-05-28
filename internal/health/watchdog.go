package health

// watchdog.go — Perro guardián de nodos
//
// El Watchdog es el componente que corre en el MASTER y monitorea la salud
// de todos los workers registrados.
//
// FUNCIONAMIENTO:
//   1. Cada vez que un worker envía un heartbeat, el watchdog resetea su timer.
//   2. Si el timer de un worker expira (no mandó heartbeat a tiempo),
//      el watchdog notifica a la FSM para que actualice el estado.
//   3. Si la FSM marca un nodo como DEAD, el watchdog activa la replanificación:
//      los contenedores del nodo muerto son reprogramados en otros nodos.
//
// TOLERANCIA A FALLOS EN ACCIÓN:
//   Nodo 2 se apaga → Watchdog detecta falta de heartbeat → FSM: HEALTHY → DEGRADED
//   → más tiempo → FSM: DEGRADED → DEAD → Watchdog llama a Reschedule()
//   → Scheduler elige nodo alternativo → Contenedores del nodo 2 reaparecen en nodo 3
//
// Esto es exactamente lo que hace Kubernetes con sus controllers y el
// node lifecycle controller.

import (
	"context"
	"log"
	"sync"
	"time"

	"orquestador/internal/types"
	"orquestador/internal/cluster"
)

// Watchdog monitorea la salud de todos los workers y reacciona a los fallos.
type Watchdog struct {
	mu   sync.Mutex
	fsms map[string]*NodeFSM // nodeID → FSM del nodo

	store     *cluster.Store
	scheduler *cluster.Scheduler

	// Función de callback llamada cuando un nodo muere y hay que reprogramar
	// sus contenedores. El Watchdog no sabe cómo programar contenedores;
	// delega en quien lo cree.
	reschedule func(deadNodeID string, containers []*types.Container)
}

// NewWatchdog crea un Watchdog para el cluster.
func NewWatchdog(store *cluster.Store, scheduler *cluster.Scheduler) *Watchdog {
	return &Watchdog{
		fsms:      make(map[string]*NodeFSM),
		store:     store,
		scheduler: scheduler,
	}
}

// OnReschedule registra la función que se llama cuando hay que reprogramar
// contenedores de un nodo muerto.
func (w *Watchdog) OnReschedule(fn func(deadNodeID string, containers []*types.Container)) {
	w.reschedule = fn
}

// RegisterNode registra un nodo nuevo para ser monitoreado.
func (w *Watchdog) RegisterNode(nodeID string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	fsm := NewNodeFSM(nodeID)

	// Configurar callbacks de la FSM
	fsm.OnDegraded(func(id string) {
		log.Printf("[Watchdog] ⚠️  NODO DEGRADADO: %s (sin heartbeats recientes)", id)
		_ = w.store.MarkNodeDegraded(id)
	})

	fsm.OnDead(func(id string) {
		log.Printf("[Watchdog] ☠️  NODO MUERTO: %s — iniciando reprogramación", id)
		_ = w.store.MarkNodeDead(id)
		w.handleNodeDeath(id)
	})

	fsm.OnRecovered(func(id string) {
		log.Printf("[Watchdog] ✅ NODO RECUPERADO: %s", id)
	})

	w.fsms[nodeID] = fsm
}

// RecordHeartbeat notifica al Watchdog que se recibió un heartbeat de un nodo.
func (w *Watchdog) RecordHeartbeat(nodeID string) {
	w.mu.Lock()
	fsm, ok := w.fsms[nodeID]
	w.mu.Unlock()

	if !ok {
		return
	}

	fsm.RecordHeartbeat()
}

// GetNodeStatus devuelve el estado de salud de un nodo según el Watchdog.
func (w *Watchdog) GetNodeStatus(nodeID string) types.NodeStatus {
	w.mu.Lock()
	fsm, ok := w.fsms[nodeID]
	w.mu.Unlock()

	if !ok {
		return types.NodeStatusDead
	}

	return fsm.State()
}

// Start inicia el loop de chequeo del Watchdog. Bloquea hasta que ctx se cancele.
func (w *Watchdog) Start(ctx context.Context) {
	// Chequear la salud de todos los nodos cada HeartbeatInterval
	// Si esperamos 2 intervalos sin heartbeat, empezamos a preocuparnos
	checkInterval := HeartbeatInterval
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	log.Printf("[Watchdog] Iniciado, chequeando cada %v", checkInterval)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.checkAllNodes()
		}
	}
}

// checkAllNodes revisa si algún nodo lleva demasiado tiempo sin heartbeat.
func (w *Watchdog) checkAllNodes() {
	w.mu.Lock()
	fsms := make(map[string]*NodeFSM, len(w.fsms))
	for id, fsm := range w.fsms {
		fsms[id] = fsm
	}
	w.mu.Unlock()

	for nodeID, fsm := range fsms {
		timeSinceLast := time.Since(fsm.LastHeartbeat())

		// Si no hemos oído del nodo en más de 1.5 × HeartbeatInterval, es sospechoso
		if timeSinceLast > HeartbeatInterval+HeartbeatInterval/2 {
			fsm.RecordMissedHeartbeat()
			log.Printf("[Watchdog] Nodo %s: último heartbeat hace %.0fs",
				nodeID, timeSinceLast.Seconds())
		}
	}
}

// handleNodeDeath gestiona la muerte de un nodo: reprograma sus contenedores.
func (w *Watchdog) handleNodeDeath(deadNodeID string) {
	if w.reschedule == nil {
		log.Printf("[Watchdog] No hay función de reprogramación configurada para manejar la muerte de %s", deadNodeID)
		return
	}

	// Obtener los contenedores que estaban en el nodo muerto
	containers := w.store.GetContainersByNode(deadNodeID)

	if len(containers) == 0 {
		log.Printf("[Watchdog] Nodo %s no tenía contenedores activos", deadNodeID)
		return
	}

	log.Printf("[Watchdog] Reprogramando %d contenedor(es) del nodo muerto %s", len(containers), deadNodeID)

	// Llamar al reschedule callback (definido por el master)
	w.reschedule(deadNodeID, containers)
}

// RemoveNode elimina un nodo del monitoreo (cuando se da de baja voluntariamente).
func (w *Watchdog) RemoveNode(nodeID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.fsms, nodeID)
}
