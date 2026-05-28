package api

// client.go — Cliente HTTP para workers
//
// Los workers usan este cliente para comunicarse con el master:
//   - Registrarse al iniciar
//   - Enviar heartbeats periódicos
//   - Recibir acciones del master

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Client es el cliente HTTP que usan los workers para hablar con el master.
type Client struct {
	masterAddr string
	nodeID     string
	http       *http.Client
}

// NewClient crea un cliente para el master en la dirección dada.
func NewClient(masterAddr, nodeID string) *Client {
	return &Client{
		masterAddr: masterAddr,
		nodeID:     nodeID,
		http: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Register registra este worker en el master.
func (c *Client) Register(req RegisterRequest) (*RegisterResponse, error) {
	var resp RegisterResponse
	if err := c.post("/api/register", req, &resp); err != nil {
		return nil, fmt.Errorf("registro fallido: %w", err)
	}
	if !resp.Accepted {
		return nil, fmt.Errorf("master rechazó el registro")
	}
	return &resp, nil
}

// Heartbeat envía un heartbeat al master y devuelve las acciones a ejecutar.
func (c *Client) Heartbeat(req HeartbeatRequest) (*HeartbeatResponse, error) {
	var resp HeartbeatResponse
	if err := c.post("/api/heartbeat", req, &resp); err != nil {
		return nil, fmt.Errorf("heartbeat fallido: %w", err)
	}
	return &resp, nil
}

// post es un helper que hace una petición POST JSON y decodifica la respuesta.
func (c *Client) post(path string, body, out interface{}) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("serializar body: %w", err)
	}

	url := c.masterAddr + path
	resp, err := c.http.Post(url, "application/json", bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		var errResp ErrorResponse
		_ = json.NewDecoder(resp.Body).Decode(&errResp)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errResp.Error)
	}

	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decodificar respuesta: %w", err)
		}
	}

	return nil
}
