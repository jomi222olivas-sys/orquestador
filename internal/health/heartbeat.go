package health

// heartbeat.go — Sistema de latidos de red
//
// Los heartbeats ("latidos de red") son mensajes periódicos que los workers
// envían al master para decirle "sigo vivo y aquí están mis estadísticas".
//
// Es el mismo principio que un marcapasos: si los latidos se detienen,
// el sistema sabe que algo está mal.
//
// PROTOCOLO:
//   Worker → POST /api/heartbeat → Master
//   Payload: {node_id, available_memory, containers_running}
//   Response: {ok: true, actions: [...]}  ← el master puede mandar órdenes
//
// Las "actions" en la respuesta permiten al master enviar órdenes al worker
// sin necesitar una conexión activa (el worker hace polling con los heartbeats).
// Esto es más simple y robusto que mantener conexiones bidireccionales
// permanentes (aunque gRPC streaming sería la alternativa "profesional").

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"orquestador/internal/types"
)

const (
	// Intervalo entre heartbeats del worker al master
	HeartbeatInterval = 5 * time.Second

	// Timeout para cada petición de heartbeat
	heartbeatTimeout = 3 * time.Second
)

// HeartbeatSender envía heartbeats periódicos desde un worker al master.
type HeartbeatSender struct {
	nodeID     string
	masterAddr string
	client     *http.Client

	// Proveedor de estadísticas actuales del worker
	statsProvider func() types.HeartbeatRequest

	// Callback que se llama cuando el master envía una acción al worker
	onAction func(action types.Action)
}

// NewHeartbeatSender crea un sender que enviará heartbeats al master dado.
func NewHeartbeatSender(nodeID, masterAddr string, statsProvider func() types.HeartbeatRequest) *HeartbeatSender {
	return &HeartbeatSender{
		nodeID:        nodeID,
		masterAddr:    masterAddr,
		client:        &http.Client{Timeout: heartbeatTimeout},
		statsProvider: statsProvider,
	}
}

// OnAction registra el callback que se invoca cuando el master envía una acción al worker.
func (s *HeartbeatSender) OnAction(fn func(types.Action)) {
	s.onAction = fn
}

// Start inicia el loop de heartbeats. Bloquea hasta que el contexto sea cancelado.
func (s *HeartbeatSender) Start(ctx context.Context) {
	ticker := time.NewTicker(HeartbeatInterval)
	defer ticker.Stop()

	log.Printf("[Heartbeat %s] Iniciando, enviando cada %v a %s", s.nodeID, HeartbeatInterval, s.masterAddr)

	for {
		select {
		case <-ctx.Done():
			log.Printf("[Heartbeat %s] Detenido", s.nodeID)
			return
		case <-ticker.C:
			if err := s.send(); err != nil {
				log.Printf("[Heartbeat %s] Error enviando: %v", s.nodeID, err)
			}
		}
	}
}

// send envía un heartbeat y procesa la respuesta.
func (s *HeartbeatSender) send() error {
	req := s.statsProvider()
	req.NodeID = s.nodeID

	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("serializar heartbeat: %w", err)
	}

	url := fmt.Sprintf("%s/api/heartbeat", s.masterAddr)
	httpResp, err := s.client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		return fmt.Errorf("master respondió con status %d", httpResp.StatusCode)
	}

	var resp types.HeartbeatResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&resp); err != nil {
		return fmt.Errorf("decodificar respuesta: %w", err)
	}

	// Procesar acciones enviadas por el master en la respuesta
	if len(resp.Actions) > 0 {
		log.Printf("[Heartbeat %s] Master envió %d acción(es)", s.nodeID, len(resp.Actions))
		for _, action := range resp.Actions {
			log.Printf("[Heartbeat %s] Acción: %s (container: %s)", s.nodeID, action.Type, action.ContainerID)
			if s.onAction != nil {
				go s.onAction(action)
			}
		}
	}

	return nil
}
