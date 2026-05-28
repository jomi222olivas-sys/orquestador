package network

// ipam.go — IP Address Management
//
// El IPAM es el módulo que asigna y libera direcciones IP de forma ordenada,
// evitando colisiones entre contenedores.
//
// Usamos la subred 10.100.0.0/16 para la red interna del cluster:
//   10.100.0.1  → gateway (interfaz del bridge en el host)
//   10.100.0.2+ → contenedores
//
// La estructura es simple: un mapa de IP usadas protegido por un mutex.

import (
	"fmt"
	"net"
	"sync"
)

const (
	// Subred privada para los contenedores
	containerSubnet = "10.100.0.0/16"
	// Gateway: la IP del bridge en el host (también es la IP del host dentro de la red de contenedores)
	GatewayIP = "10.100.0.1"
	// Primera IP disponible para contenedores
	firstContainerIP = "10.100.0.2"
)

// IPAM gestiona la asignación de direcciones IP para contenedores.
type IPAM struct {
	mu       sync.Mutex
	subnet   *net.IPNet
	used     map[string]string // IP → containerID
	nextIP   net.IP
}

// NewIPAM crea un nuevo gestor de IPs para la subred de contenedores.
func NewIPAM() (*IPAM, error) {
	_, subnet, err := net.ParseCIDR(containerSubnet)
	if err != nil {
		return nil, fmt.Errorf("parsear subred: %w", err)
	}

	return &IPAM{
		subnet: subnet,
		used:   make(map[string]string),
		nextIP: net.ParseIP(firstContainerIP).To4(),
	}, nil
}

// Allocate asigna una nueva dirección IP a un contenedor.
// Retorna la IP en formato CIDR (ej. "10.100.0.2/16").
func (m *IPAM) Allocate(containerID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Buscar la siguiente IP disponible en la subred
	for {
		if !m.subnet.Contains(m.nextIP) {
			return "", fmt.Errorf("no hay más IPs disponibles en la subred %s", containerSubnet)
		}

		ip := m.nextIP.String()
		m.incrementIP()

		// Saltar la IP del gateway
		if ip == GatewayIP {
			continue
		}

		// Verificar que no esté ya asignada
		if _, inUse := m.used[ip]; !inUse {
			m.used[ip] = containerID
			_, bits := m.subnet.Mask.Size()
			prefix, _ := m.subnet.Mask.Size()
			_ = bits
			return fmt.Sprintf("%s/%d", ip, prefix), nil
		}
	}
}

// Release libera la IP de un contenedor, devolviéndola al pool.
func (m *IPAM) Release(containerID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for ip, id := range m.used {
		if id == containerID {
			delete(m.used, ip)
			return
		}
	}
}

// GetByContainer devuelve la IP asignada a un contenedor dado.
func (m *IPAM) GetByContainer(containerID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for ip, id := range m.used {
		if id == containerID {
			_, prefix, _ := net.ParseCIDR(containerSubnet)
			ones, _ := prefix.Mask.Size()
			return fmt.Sprintf("%s/%d", ip, ones), true
		}
	}
	return "", false
}

// List devuelve un snapshot de las asignaciones actuales.
func (m *IPAM) List() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()

	result := make(map[string]string, len(m.used))
	for ip, id := range m.used {
		result[ip] = id
	}
	return result
}

// incrementIP avanza nextIP al siguiente valor en la subred.
func (m *IPAM) incrementIP() {
	for i := len(m.nextIP) - 1; i >= 0; i-- {
		m.nextIP[i]++
		if m.nextIP[i] != 0 {
			break
		}
	}
}

// GatewayAddr devuelve la dirección CIDR del gateway.
func GatewayAddr() string {
	_, subnet, _ := net.ParseCIDR(containerSubnet)
	ones, _ := subnet.Mask.Size()
	return fmt.Sprintf("%s/%d", GatewayIP, ones)
}
