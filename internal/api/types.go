package api

// types.go - Aliases a orquestador/internal/types para mantener compatibilidad.
// Los tipos reales están en internal/types para romper el ciclo de importación.

import "orquestador/internal/types"

type NodeStatus        = types.NodeStatus
type Node              = types.Node
type ContainerStatus   = types.ContainerStatus
type Container         = types.Container
type RegisterRequest   = types.RegisterRequest
type RegisterResponse  = types.RegisterResponse
type HeartbeatRequest  = types.HeartbeatRequest
type HeartbeatResponse = types.HeartbeatResponse
type ActionType        = types.ActionType
type Action            = types.Action
type ScheduleRequest   = types.ScheduleRequest
type ScheduleResponse  = types.ScheduleResponse
type ErrorResponse     = types.ErrorResponse

const (
NodeStatusHealthy  = types.NodeStatusHealthy
NodeStatusDegraded = types.NodeStatusDegraded
NodeStatusDead     = types.NodeStatusDead

ContainerStatusPending = types.ContainerStatusPending
ContainerStatusRunning = types.ContainerStatusRunning
ContainerStatusStopped = types.ContainerStatusStopped
ContainerStatusFailed  = types.ContainerStatusFailed

ActionRunContainer  = types.ActionRunContainer
ActionStopContainer = types.ActionStopContainer
)
