package network

// bridge.go — Puente de red Linux (Linux Bridge)
//
// Un bridge de Linux es un switch virtual a nivel de software.
// Funciona igual que un switch físico: reenvía frames Ethernet entre
// las interfaces que están conectadas a él.
//
// En el contexto de contenedores:
//
//   HOST
//   ┌────────────────────────────────────────────┐
//   │                                            │
//   │  ┌──────────┐    ┌──────────┐              │
//   │  │ Container│    │Container │              │
//   │  │    A     │    │    B     │              │
//   │  └────┬─────┘    └────┬─────┘              │
//   │       │veth-a-host    │veth-b-host         │
//   │  ┌────▼───────────────▼────────────────┐   │
//   │  │         orq0 (bridge)               │   │
//   │  │         10.100.0.1/16               │   │
//   │  └────────────────────────────────────-┘   │
//   │                    │                        │
//   │               eth0 (internet)               │
//   └────────────────────────────────────────────┘
//
// Los contenedores A y B pueden comunicarse a través del bridge
// como si estuvieran en la misma red física.

import (
	"fmt"
	"net"
	"os"

	"github.com/vishvananda/netlink"
)

const BridgeName = "orq0"

// CreateBridge crea el bridge de red principal del orquestador.
// Si el bridge ya existe, lo devuelve tal cual.
func CreateBridge() error {
	// Verificar si el bridge ya existe
	if _, err := netlink.LinkByName(BridgeName); err == nil {
		return nil // ya existe
	}

	// Crear el bridge
	la := netlink.NewLinkAttrs()
	la.Name = BridgeName

	bridge := &netlink.Bridge{LinkAttrs: la}
	if err := netlink.LinkAdd(bridge); err != nil {
		return fmt.Errorf("crear bridge %s: %w", BridgeName, err)
	}

	// Asignar la IP del gateway al bridge.
	// Esta IP es la que los contenedores usarán como gateway por defecto.
	addr, err := netlink.ParseAddr(GatewayAddr())
	if err != nil {
		return fmt.Errorf("parsear dirección gateway: %w", err)
	}

	link, err := netlink.LinkByName(BridgeName)
	if err != nil {
		return fmt.Errorf("obtener bridge recién creado: %w", err)
	}

	if err := netlink.AddrAdd(link, addr); err != nil {
		return fmt.Errorf("asignar IP al bridge: %w", err)
	}

	// Activar el bridge (equivale a `ip link set orq0 up`)
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("activar bridge: %w", err)
	}

	// Habilitar IP forwarding en el kernel.
	// Sin esto, el kernel no reenviará paquetes entre interfaces.
	if err := enableIPForwarding(); err != nil {
		return fmt.Errorf("habilitar IP forwarding: %w", err)
	}

	return nil
}

// DeleteBridge elimina el bridge del orquestador.
// Debe llamarse solo cuando el orquestador se cierra completamente.
func DeleteBridge() error {
	link, err := netlink.LinkByName(BridgeName)
	if err != nil {
		if _, ok := err.(netlink.LinkNotFoundError); ok {
			return nil // ya no existe
		}
		return fmt.Errorf("buscar bridge: %w", err)
	}

	// Desactivar antes de eliminar
	_ = netlink.LinkSetDown(link)

	if err := netlink.LinkDel(link); err != nil {
		return fmt.Errorf("eliminar bridge: %w", err)
	}

	return nil
}

// BridgeExists comprueba si el bridge del orquestador está activo.
func BridgeExists() bool {
	link, err := netlink.LinkByName(BridgeName)
	if err != nil {
		return false
	}
	return link.Attrs().Flags&net.FlagUp != 0
}

// enableIPForwarding activa el reenvío de paquetes IP en el kernel.
// Equivale a: echo 1 > /proc/sys/net/ipv4/ip_forward
func enableIPForwarding() error {
	return os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0644)
}
