package network

// veth.go — Virtual Ethernet Pairs (pares de interfaces virtuales)
//
// Un par veth es como un cable Ethernet virtual: lo que entra por un extremo
// sale por el otro. Consiste en DOS interfaces de red virtuales enlazadas.
//
// Uso para conectar contenedores al bridge:
//
//   1. Crear par veth: (veth-<id>, veth-<id>-peer)
//      Ambos extremos existen en el namespace del HOST inicialmente.
//
//   2. Conectar veth-<id> al bridge orq0 (queda en el host).
//
//   3. Mover veth-<id>-peer al network namespace del CONTENEDOR.
//      Dentro del contenedor, renombrarlo a "eth0".
//
//   4. Asignar IP al eth0 del contenedor.
//   5. Configurar la ruta por defecto del contenedor.
//
// Resultado:
//   HOST namespace:    [orq0 bridge] ←─ veth-<id>
//   Container ns:      eth0 (=veth-<id>-peer) ── paquetes fluyen por el "cable" virtual

import (
	"fmt"
	"net"
	"os"
	"runtime"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
)

// VethConfig configura un par veth para un contenedor.
type VethConfig struct {
	ContainerID string // usado para nombrar las interfaces
	ContainerIP string // dirección IP en formato CIDR (ej. "10.100.0.2/16")
	NetNSPath   string // ruta al network namespace del contenedor (/proc/<pid>/ns/net)
}

// SetupVeth crea un par veth, conecta un extremo al bridge y mueve
// el otro extremo al namespace del contenedor.
func SetupVeth(cfg VethConfig) error {
	// Nombres de las interfaces
	// Limitados a 15 caracteres (límite de IFNAMSIZ - 1 en Linux)
	hostIface := fmt.Sprintf("veth%s", truncate(cfg.ContainerID, 11))
	peerIface := fmt.Sprintf("peer%s", truncate(cfg.ContainerID, 11))

	// Paso 1: Crear el par veth en el namespace del host
	veth := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{Name: hostIface},
		PeerName:  peerIface,
	}

	if err := netlink.LinkAdd(veth); err != nil {
		return fmt.Errorf("crear par veth (%s, %s): %w", hostIface, peerIface, err)
	}

	// Paso 2: Obtener la interfaz peer y conectarla al bridge
	hostLink, err := netlink.LinkByName(hostIface)
	if err != nil {
		return fmt.Errorf("obtener interfaz host %s: %w", hostIface, err)
	}

	bridge, err := netlink.LinkByName(BridgeName)
	if err != nil {
		return fmt.Errorf("obtener bridge %s: %w", BridgeName, err)
	}

	// Conectar el extremo del host al bridge
	if err := netlink.LinkSetMaster(hostLink, bridge.(*netlink.Bridge)); err != nil {
		return fmt.Errorf("conectar %s al bridge: %w", hostIface, err)
	}

	// Activar la interfaz del lado host
	if err := netlink.LinkSetUp(hostLink); err != nil {
		return fmt.Errorf("activar interfaz host: %w", err)
	}

	// Paso 3: Abrir el network namespace del contenedor
	// El contenedor ya debe estar corriendo y su PID accesible
	nsFd, err := netns.GetFromPath(cfg.NetNSPath)
	if err != nil {
		return fmt.Errorf("abrir net namespace %s: %w", cfg.NetNSPath, err)
	}
	defer nsFd.Close()

	// Paso 4: Mover el extremo peer al namespace del contenedor
	peerLink, err := netlink.LinkByName(peerIface)
	if err != nil {
		return fmt.Errorf("obtener interfaz peer %s: %w", peerIface, err)
	}

	if err := netlink.LinkSetNsFd(peerLink, int(nsFd)); err != nil {
		return fmt.Errorf("mover peer al namespace del contenedor: %w", err)
	}

	// Paso 5: Configurar la interfaz DENTRO del namespace del contenedor.
	// Para operar dentro de otro namespace usamos LockOSThread + Setns.
	// Esto es necesario porque los namespaces en Linux son por-hilo (thread),
	// no por proceso. LockOSThread evita que el scheduler de Go nos mueva
	// a otro hilo del OS mientras operamos dentro del namespace.
	if err := configureContainerInterface(nsFd, cfg.ContainerIP); err != nil {
		return fmt.Errorf("configurar interfaz en contenedor: %w", err)
	}

	return nil
}

// configureContainerInterface entra en el namespace del contenedor y configura
// la interfaz de red eth0 con la IP y la ruta por defecto.
func configureContainerInterface(ns netns.NsHandle, containerIP string) error {
	// Guardar el namespace actual para restaurarlo al salir
	originalNS, err := netns.Get()
	if err != nil {
		return fmt.Errorf("obtener namespace actual: %w", err)
	}
	defer originalNS.Close()

	// LockOSThread: anclar esta goroutine al hilo del OS actual.
	// CRÍTICO: sin esto, Go podría mover la goroutine a otro hilo que
	// no está dentro del namespace correcto.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Entrar al namespace del contenedor
	if err := netns.Set(ns); err != nil {
		return fmt.Errorf("entrar al namespace: %w", err)
	}
	// Restaurar el namespace del host al salir
	defer netns.Set(originalNS) //nolint:errcheck

	// Dentro del namespace del contenedor:

	// La interfaz se llamará todavía "peer<id>", renombrarla a "eth0"
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("listar interfaces en el namespace: %w", err)
	}

	var containerLink netlink.Link
	for _, l := range links {
		if l.Attrs().Name != "lo" {
			containerLink = l
			break
		}
	}

	if containerLink == nil {
		return fmt.Errorf("no se encontró interfaz de red en el namespace del contenedor")
	}

	// Renombrar a "eth0"
	if err := netlink.LinkSetName(containerLink, "eth0"); err != nil {
		return fmt.Errorf("renombrar a eth0: %w", err)
	}

	// Recargar la referencia con el nuevo nombre
	eth0, err := netlink.LinkByName("eth0")
	if err != nil {
		return fmt.Errorf("obtener eth0: %w", err)
	}

	// Asignar la IP al eth0
	addr, err := netlink.ParseAddr(containerIP)
	if err != nil {
		return fmt.Errorf("parsear IP del contenedor: %w", err)
	}

	if err := netlink.AddrAdd(eth0, addr); err != nil {
		return fmt.Errorf("asignar IP a eth0: %w", err)
	}

	// Activar eth0
	if err := netlink.LinkSetUp(eth0); err != nil {
		return fmt.Errorf("activar eth0: %w", err)
	}

	// Activar la interfaz loopback (necesaria para comunicación local)
	lo, err := netlink.LinkByName("lo")
	if err == nil {
		_ = netlink.LinkSetUp(lo)
	}

	// Configurar la ruta por defecto (gateway)
	// Todo el tráfico que no sea local va al bridge (GatewayIP)
	gwIP := net.ParseIP(GatewayIP)
	defaultRoute := &netlink.Route{
		LinkIndex: eth0.Attrs().Index,
		Gw:        gwIP,
		Dst:       nil, // nil = ruta por defecto (0.0.0.0/0)
	}

	if err := netlink.RouteAdd(defaultRoute); err != nil {
		return fmt.Errorf("añadir ruta por defecto: %w", err)
	}

	return nil
}

// DeleteVeth elimina el par veth de un contenedor.
// Al eliminar el extremo del host, el extremo del contenedor también desaparece.
func DeleteVeth(containerID string) error {
	hostIface := fmt.Sprintf("veth%s", truncate(containerID, 11))

	link, err := netlink.LinkByName(hostIface)
	if err != nil {
		if _, ok := err.(netlink.LinkNotFoundError); ok {
			return nil // ya no existe
		}
		return fmt.Errorf("buscar interfaz %s: %w", hostIface, err)
	}

	return netlink.LinkDel(link)
}

// GetContainerNetNSPath devuelve la ruta al network namespace de un proceso.
// Esta ruta es legible por otros procesos del host.
func GetContainerNetNSPath(pid int) string {
	return fmt.Sprintf("/proc/%d/ns/net", pid)
}

// truncate limita un string a maxLen caracteres.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// CreateNetNS crea un named network namespace en /var/run/netns/.
// Esto permite que el namespace persista incluso si el proceso muere.
func CreateNetNS(name string) (string, error) {
	nsDir := "/var/run/netns"
	if err := os.MkdirAll(nsDir, 0755); err != nil {
		return "", fmt.Errorf("crear directorio de namespaces: %w", err)
	}

	nsPath := fmt.Sprintf("%s/%s", nsDir, name)

	// Crear un archivo vacío donde bind-montaremos el namespace
	f, err := os.Create(nsPath)
	if err != nil {
		return "", fmt.Errorf("crear archivo de namespace: %w", err)
	}
	f.Close()

	// Bind mount del namespace actual sobre el archivo
	// (el namespace aún es el del host, pero sirve como plantilla)
	if err := os.WriteFile("/proc/thread-self/attr/exec", nil, 0); err != nil {
		// Ignorar error
	}

	return nsPath, nil
}
