package api

// server.go — Servidor HTTP del Master
//
// El master expone una API HTTP JSON para:
//   - Workers: registrarse y enviar heartbeats
//   - Operadores: programar contenedores y ver el estado del cluster
//
// ENDPOINTS:
//
//   POST /api/register          Worker se registra en el cluster
//   POST /api/heartbeat         Worker envía heartbeat
//   POST /api/schedule          Programar N réplicas de un contenedor
//   GET  /api/nodes             Listar todos los nodos
//   GET  /api/containers        Listar todos los contenedores
//   DELETE /api/containers/{id} Eliminar un contenedor

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"orquestador/internal/cluster"
	"orquestador/internal/health"
)

// Server es el servidor HTTP del master node.
type Server struct {
	masterID  string
	store     *cluster.Store
	scheduler *cluster.Scheduler
	watchdog  *health.Watchdog
	httpServer *http.Server

	// Función para programar un nuevo contenedor en un nodo específico
	// (inyectada por el master para evitar dependencias circulares)
	scheduleContainer func(nodeID string, spec *Container) error
}

// ServerConfig contiene la configuración del servidor.
type ServerConfig struct {
	MasterID          string
	Store             *cluster.Store
	Scheduler         *cluster.Scheduler
	Watchdog          *health.Watchdog
	ScheduleContainer func(nodeID string, spec *Container) error
}

// NewServer crea un servidor HTTP para el master.
func NewServer(cfg ServerConfig) *Server {
	s := &Server{
		masterID:          cfg.MasterID,
		store:             cfg.Store,
		scheduler:         cfg.Scheduler,
		watchdog:          cfg.Watchdog,
		scheduleContainer: cfg.ScheduleContainer,
	}
	return s
}

// Start inicia el servidor HTTP en la dirección dada.
func (s *Server) Start(ctx context.Context, addr string) error {
	mux := http.NewServeMux()

	// Registrar rutas
	mux.HandleFunc("/api/register", s.handleRegister)
	mux.HandleFunc("/api/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("/api/schedule", s.handleSchedule)
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/containers", s.handleContainers)
	mux.HandleFunc("/api/health", s.handleHealthCheck)

	s.httpServer = &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	log.Printf("[API] Master '%s' escuchando en %s", s.masterID, addr)

	// Cerrar el servidor cuando el contexto se cancele
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.httpServer.Shutdown(shutdownCtx)
	}()

	if err := s.httpServer.ListenAndServe(); err != http.ErrServerClosed {
		return fmt.Errorf("servidor HTTP: %w", err)
	}
	return nil
}

// --- Handlers ---

// handleRegister procesa el registro de un nuevo worker.
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, "payload inválido: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.NodeID == "" || req.Address == "" {
		writeError(w, "node_id y address son obligatorios", http.StatusBadRequest)
		return
	}

	node := &Node{
		ID:              req.NodeID,
		Address:         req.Address,
		Status:          NodeStatusHealthy,
		TotalMemory:     req.TotalMemory,
		AvailableMemory: req.AvailableMemory,
		CPUCores:        req.CPUCores,
		Containers:      []string{},
		RegisteredAt:    time.Now(),
		LastHeartbeat:   time.Now(),
	}

	if err := s.store.RegisterNode(node); err != nil {
		writeError(w, "error registrando nodo: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Registrar en el watchdog para monitorear sus heartbeats
	s.watchdog.RegisterNode(req.NodeID)

	log.Printf("[API] Nodo registrado: %s (%s), RAM: %d MB",
		req.NodeID, req.Address, req.TotalMemory/(1024*1024))

	writeJSON(w, RegisterResponse{
		Accepted: true,
		MasterID: s.masterID,
	})
}

// handleHeartbeat procesa los heartbeats de los workers.
func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req HeartbeatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, "payload inválido", http.StatusBadRequest)
		return
	}

	// Registrar el heartbeat en el watchdog (resetea el timer de muerte)
	s.watchdog.RecordHeartbeat(req.NodeID)

	// Actualizar el estado del nodo en el store
	if err := s.store.UpdateNodeHeartbeat(req.NodeID, req.AvailableMemory, req.Containers); err != nil {
		// No es fatal: puede que el store no sea el líder en este momento
		log.Printf("[API] Advertencia actualizando heartbeat de %s: %v", req.NodeID, err)
	}

	// Obtener acciones pendientes para este worker
	// (contenedores que el master quiere que ejecute o detenga)
	actions := s.getPendingActions(req.NodeID)

	writeJSON(w, HeartbeatResponse{OK: true, Actions: actions})
}

// handleSchedule procesa solicitudes de programación de contenedores.
func (s *Server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	var req ScheduleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, "payload inválido: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Validaciones básicas
	if req.Image == "" {
		writeError(w, "image es obligatorio", http.StatusBadRequest)
		return
	}
	if req.Replicas <= 0 {
		req.Replicas = 1
	}
	if req.Memory <= 0 {
		req.Memory = 64 * 1024 * 1024 // 64 MB por defecto
	}

	log.Printf("[API] Programando %d réplica(s) de '%s' (RAM: %d MB cada una)",
		req.Replicas, req.Image, req.Memory/(1024*1024))

	// Usar el scheduler para encontrar nodos para cada réplica
	nodeIDs, err := s.scheduler.ScheduleMultiple(&req)
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	var containerIDs []string
	var errs []string
	failed := 0

	for i, nodeID := range nodeIDs {
		containerID := fmt.Sprintf("ctr-%s-%d-%d", req.Image[len(req.Image)-4:], time.Now().UnixNano(), i)

		container := &Container{
			ID:        containerID,
			Image:     req.Image,
			Command:   req.Command,
			Status:    ContainerStatusPending,
			NodeID:    nodeID,
			Memory:    req.Memory,
			CPU:       req.CPU,
			CreatedAt: time.Now(),
		}

		// Registrar en el store del cluster
		if err := s.store.AddContainer(container); err != nil {
			errs = append(errs, fmt.Sprintf("réplica %d: %v", i+1, err))
			failed++
			continue
		}

		// Ordenar al worker que ejecute el contenedor
		if s.scheduleContainer != nil {
			if err := s.scheduleContainer(nodeID, container); err != nil {
				errs = append(errs, fmt.Sprintf("réplica %d en nodo %s: %v", i+1, nodeID, err))
				failed++
				continue
			}
		}

		containerIDs = append(containerIDs, containerID)
	}

	writeJSON(w, ScheduleResponse{
		ContainerIDs: containerIDs,
		Scheduled:    len(containerIDs),
		Failed:       failed,
		Errors:       errs,
	})
}

// handleNodes devuelve la lista de todos los nodos del cluster.
func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, "método no permitido", http.StatusMethodNotAllowed)
		return
	}

	nodes := s.store.GetAllNodes()

	// Enriquecer con el estado del watchdog
	for _, node := range nodes {
		node.Status = s.watchdog.GetNodeStatus(node.ID)
	}

	writeJSON(w, map[string]interface{}{
		"nodes": nodes,
		"total": len(nodes),
	})
}

// handleContainers devuelve la lista de contenedores del cluster.
func (s *Server) handleContainers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		containers := s.store.GetAllContainers()
		writeJSON(w, map[string]interface{}{
			"containers": containers,
			"total":      len(containers),
		})

	case http.MethodDelete:
		// DELETE /api/containers/{id}
		parts := strings.Split(r.URL.Path, "/")
		if len(parts) < 4 || parts[3] == "" {
			writeError(w, "falta el ID del contenedor en la URL", http.StatusBadRequest)
			return
		}
		containerID := parts[3]
		if err := s.store.RemoveContainer(containerID); err != nil {
			writeError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]string{"status": "eliminado", "id": containerID})

	default:
		writeError(w, "método no permitido", http.StatusMethodNotAllowed)
	}
}

// handleHealthCheck es un endpoint simple para verificar que el master está activo.
func (s *Server) handleHealthCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]string{
		"status":    "ok",
		"master_id": s.masterID,
	})
}

// getPendingActions devuelve las acciones pendientes para un worker:
// los contenedores asignados a ese nodo que aún no se han iniciado.
// Marca los contenedores como "running" para no re-enviarlos en el próximo heartbeat.
func (s *Server) getPendingActions(nodeID string) []Action {
	containers := s.store.GetContainersByNode(nodeID)
	var actions []Action
	for _, c := range containers {
		if c.Status == ContainerStatusPending {
			spec := *c // copia para evitar race con el slice
			actions = append(actions, Action{
				Type:          ActionRunContainer,
				ContainerID:   c.ID,
				ContainerSpec: &spec,
			})
		}
	}
	// Marcar como running para no re-enviar en el siguiente heartbeat
	for _, a := range actions {
		s.store.UpdateContainerStatus(a.ContainerID, ContainerStatusRunning)
		log.Printf("[API] Enviando orden de ejecución al worker %s: contenedor %s", nodeID, a.ContainerID)
	}
	return actions
}

// --- Helpers ---

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[API] Error serializando respuesta: %v", err)
	}
}

func writeError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(ErrorResponse{Error: msg})
}
