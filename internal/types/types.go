package types

// types.go — Tipos compartidos del cluster (sin dependencias internas)
//
// Este paquete existe para romper el ciclo de importación:
//   api → cluster → api  y  api → health → api
//
// Los paquetes cluster y health importan este paquete en lugar de api.
// El paquete api define aliases a estos tipos para mantener compatibilidad.

import "time"

// NodeStatus representa el estado de salud de un nodo worker.
type NodeStatus string

const (
	NodeStatusHealthy  NodeStatus = "healthy"
	NodeStatusDegraded NodeStatus = "degraded"
	NodeStatusDead     NodeStatus = "dead"
)

// Node representa un nodo worker en el cluster.
type Node struct {
	ID              string     `json:"id"`
	Address         string     `json:"address"`
	Status          NodeStatus `json:"status"`
	TotalMemory     int64      `json:"total_memory"`
	AvailableMemory int64      `json:"available_memory"`
	CPUCores        int        `json:"cpu_cores"`
	Containers      []string   `json:"containers"`
	LastHeartbeat   time.Time  `json:"last_heartbeat"`
	RegisteredAt    time.Time  `json:"registered_at"`
}

// ContainerStatus representa el estado de un contenedor.
type ContainerStatus string

const (
	ContainerStatusPending  ContainerStatus = "pending"
	ContainerStatusRunning  ContainerStatus = "running"
	ContainerStatusStopped  ContainerStatus = "stopped"
	ContainerStatusFailed   ContainerStatus = "failed"
)

// Container representa un contenedor en el cluster.
type Container struct {
	ID        string          `json:"id"`
	Image     string          `json:"image"`
	Command   []string        `json:"command"`
	Status    ContainerStatus `json:"status"`
	NodeID    string          `json:"node_id"`
	Memory    int64           `json:"memory"`
	CPU       int64           `json:"cpu"`
	CreatedAt time.Time       `json:"created_at"`
}

// RegisterRequest es enviado por workers cuando se unen al cluster.
type RegisterRequest struct {
	NodeID          string `json:"node_id"`
	Address         string `json:"address"`
	TotalMemory     int64  `json:"total_memory"`
	AvailableMemory int64  `json:"available_memory"`
	CPUCores        int    `json:"cpu_cores"`
}

// RegisterResponse es la respuesta del master al registro.
type RegisterResponse struct {
	Accepted bool   `json:"accepted"`
	MasterID string `json:"master_id"`
}

// HeartbeatRequest es enviado por workers periódicamente.
type HeartbeatRequest struct {
	NodeID          string   `json:"node_id"`
	AvailableMemory int64    `json:"available_memory"`
	Containers      []string `json:"containers"`
}

// HeartbeatResponse contiene acciones que el worker debe ejecutar.
type HeartbeatResponse struct {
	OK      bool     `json:"ok"`
	Actions []Action `json:"actions,omitempty"`
}

// ActionType define el tipo de acción solicitada por el master.
type ActionType string

const (
	ActionRunContainer  ActionType = "run_container"
	ActionStopContainer ActionType = "stop_container"
)

// Action es una orden del master al worker.
type Action struct {
	Type          ActionType `json:"type"`
	ContainerID   string     `json:"container_id"`
	ContainerSpec *Container `json:"container_spec,omitempty"`
}

// ScheduleRequest es enviado al master para programar contenedores.
type ScheduleRequest struct {
	Image    string   `json:"image"`
	Command  []string `json:"command"`
	Replicas int      `json:"replicas"`
	Memory   int64    `json:"memory"`
	CPU      int64    `json:"cpu"`
}

// ScheduleResponse es la respuesta del master a una solicitud de programación.
type ScheduleResponse struct {
	ContainerIDs []string `json:"container_ids"`
	Scheduled    int      `json:"scheduled"`
	Failed       int      `json:"failed"`
	Errors       []string `json:"errors,omitempty"`
}

// ErrorResponse es la respuesta genérica de error de la API.
type ErrorResponse struct {
	Error string `json:"error"`
}
