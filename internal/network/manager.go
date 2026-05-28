package network

// manager.go — Gestor del ciclo de vida de la red de contenedores
//
// NetworkManager es el punto de entrada principal para las operaciones de red.
// Coordina el IPAM, el bridge, los pares veth y el NAT.
//
// Ciclo de vida típico:
//
//   1. NetworkManager.Setup()
//      → Crea el bridge orq0
//      → Configura las reglas de iptables (NAT + forwarding)
//
//   2. Para cada contenedor nuevo:
//      NetworkManager.ConnectContainer(containerID, containerPID)
//      → Asigna una IP
//      → Crea el par veth
//      → Conecta el peer al namespace de red del contenedor
//
//   3. Para cada contenedor que termina:
//      NetworkManager.DisconnectContainer(containerID)
//      → Elimina el par veth
//      → Libera la IP
//
//   4. NetworkManager.Teardown()
//      → Elimina las reglas de iptables
//      → Elimina el bridge

import (
	"fmt"
	"log"
	"sync"
)

// NetworkManager gestiona la infraestructura de red de todos los contenedores.
type NetworkManager struct {
	mu   sync.Mutex
	ipam *IPAM
}

// NewNetworkManager crea un NetworkManager listo para usar.
func NewNetworkManager() (*NetworkManager, error) {
	ipam, err := NewIPAM()
	if err != nil {
		return nil, fmt.Errorf("crear IPAM: %w", err)
	}

	return &NetworkManager{ipam: ipam}, nil
}

// Setup inicializa toda la infraestructura de red.
// Debe llamarse una sola vez al arrancar el worker.
func (m *NetworkManager) Setup() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	log.Println("[Red] Creando bridge", BridgeName)
	if err := CreateBridge(); err != nil {
		return fmt.Errorf("crear bridge: %w", err)
	}

	log.Println("[Red] Configurando NAT (iptables)")
	if err := SetupNAT(); err != nil {
		return fmt.Errorf("configurar NAT: %w", err)
	}

	log.Printf("[Red] Red lista. Gateway: %s, Subred: %s", GatewayIP, containerSubnet)
	return nil
}

// ConnectContainer asigna una IP y conecta un contenedor a la red.
// netNSPath es la ruta al network namespace del contenedor
// (normalmente /proc/<pid>/ns/net).
func (m *NetworkManager) ConnectContainer(containerID string, netNSPath string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Asignar IP al contenedor
	ip, err := m.ipam.Allocate(containerID)
	if err != nil {
		return "", fmt.Errorf("asignar IP a %s: %w", containerID, err)
	}

	log.Printf("[Red] Asignando IP %s al contenedor %s", ip, containerID)

	// Crear par veth y configurar la red del contenedor
	cfg := VethConfig{
		ContainerID: containerID,
		ContainerIP: ip,
		NetNSPath:   netNSPath,
	}

	if err := SetupVeth(cfg); err != nil {
		m.ipam.Release(containerID) // liberar la IP si falla la configuración de red
		return "", fmt.Errorf("configurar veth para %s: %w", containerID, err)
	}

	log.Printf("[Red] Contenedor %s conectado con IP %s", containerID, ip)
	return ip, nil
}

// DisconnectContainer desconecta un contenedor de la red y libera sus recursos.
func (m *NetworkManager) DisconnectContainer(containerID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	log.Printf("[Red] Desconectando contenedor %s", containerID)

	if err := DeleteVeth(containerID); err != nil {
		log.Printf("[Red] Advertencia: error eliminando veth de %s: %v", containerID, err)
	}

	m.ipam.Release(containerID)
	return nil
}

// Teardown limpia toda la infraestructura de red.
// Debe llamarse cuando el worker se apaga.
func (m *NetworkManager) Teardown() {
	m.mu.Lock()
	defer m.mu.Unlock()

	log.Println("[Red] Eliminando reglas de iptables")
	if err := TeardownNAT(); err != nil {
		log.Printf("[Red] Advertencia al limpiar NAT: %v", err)
	}

	log.Println("[Red] Eliminando bridge", BridgeName)
	if err := DeleteBridge(); err != nil {
		log.Printf("[Red] Advertencia al eliminar bridge: %v", err)
	}
}

// GetContainerIP devuelve la IP asignada a un contenedor.
func (m *NetworkManager) GetContainerIP(containerID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ipam.GetByContainer(containerID)
}

// ListAllocations devuelve un snapshot de las asignaciones IP actuales.
func (m *NetworkManager) ListAllocations() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ipam.List()
}
