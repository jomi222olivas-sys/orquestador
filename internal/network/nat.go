package network

// nat.go — Traducción de Direcciones de Red (NAT) con iptables
//
// Los contenedores viven en una red privada (10.100.0.0/16) que no es
// accesible desde el exterior. Para que puedan salir a internet, usamos
// NAT (Network Address Translation):
//
//   Contenedor (10.100.0.2) → Bridge → Host (eth0 con IP pública)
//
// El kernel reescribe los paquetes salientes para que parezcan venir
// del host, y mantiene una tabla de conexiones para reenviar las
// respuestas de vuelta al contenedor correcto.
//
// Tipo de NAT que usamos: MASQUERADE
//   - SNAT (Source NAT): cambia la IP origen de los paquetes salientes.
//   - MASQUERADE: variante de SNAT que usa automáticamente la IP de la
//     interfaz de salida (útil cuando la IP puede cambiar, ej. DHCP).
//
// Reglas de iptables que configuramos:
//
//   # NAT para tráfico saliente de los contenedores
//   iptables -t nat -A POSTROUTING -s 10.100.0.0/16 ! -d 10.100.0.0/16 -j MASQUERADE
//
//   # Permitir tráfico entre el bridge y el exterior
//   iptables -A FORWARD -i orq0 -j ACCEPT
//   iptables -A FORWARD -o orq0 -j ACCEPT

import (
	"fmt"
	"os/exec"
)

// SetupNAT configura las reglas de iptables para NAT y forwarding.
// Debe llamarse una vez cuando el bridge es creado.
func SetupNAT() error {
	rules := [][]string{
		// POSTROUTING: modificar paquetes SALIENTES de la red de contenedores
		// hacia internet. MASQUERADE cambia la IP origen a la del host.
		// "! -d 10.100.0.0/16": solo para paquetes que NO van a la subred
		// de contenedores (tráfico entre contenedores no necesita NAT).
		{"-t", "nat", "-A", "POSTROUTING",
			"-s", containerSubnet,
			"!", "-d", containerSubnet,
			"-j", "MASQUERADE"},

		// FORWARD: permitir que el kernel reenvíe paquetes que vienen del bridge
		{"-A", "FORWARD", "-i", BridgeName, "-j", "ACCEPT"},

		// FORWARD: permitir que el kernel reenvíe paquetes que van al bridge
		{"-A", "FORWARD", "-o", BridgeName, "-j", "ACCEPT"},
	}

	for _, rule := range rules {
		if err := runIPTables(rule...); err != nil {
			// Ignorar error si la regla ya existe (-A puede fallar con "already exists")
			// En producción deberíamos verificar el tipo de error más cuidadosamente
			_ = err
		}
	}

	return nil
}

// TeardownNAT elimina las reglas de iptables creadas por SetupNAT.
// Debe llamarse cuando el orquestador se cierra.
func TeardownNAT() error {
	rules := [][]string{
		{"-t", "nat", "-D", "POSTROUTING",
			"-s", containerSubnet,
			"!", "-d", containerSubnet,
			"-j", "MASQUERADE"},
		{"-D", "FORWARD", "-i", BridgeName, "-j", "ACCEPT"},
		{"-D", "FORWARD", "-o", BridgeName, "-j", "ACCEPT"},
	}

	var lastErr error
	for _, rule := range rules {
		if err := runIPTables(rule...); err != nil {
			lastErr = err
		}
	}

	return lastErr
}

// AddPortForwarding expone un puerto del contenedor en el host.
// Esto permite acceder al servicio del contenedor desde fuera del host.
//
// Ejemplo:
//   AddPortForwarding("10.100.0.2", 80, 8080)
//   → El puerto 8080 del host apunta al puerto 80 del contenedor
func AddPortForwarding(containerIP string, containerPort, hostPort int) error {
	// PREROUTING: redirigir tráfico entrante al host hacia el contenedor
	err := runIPTables(
		"-t", "nat", "-A", "PREROUTING",
		"-p", "tcp",
		"--dport", fmt.Sprintf("%d", hostPort),
		"-j", "DNAT",
		"--to-destination", fmt.Sprintf("%s:%d", containerIP, containerPort),
	)
	if err != nil {
		return fmt.Errorf("añadir regla PREROUTING: %w", err)
	}

	// OUTPUT: mismo redirect para conexiones locales (desde el propio host)
	err = runIPTables(
		"-t", "nat", "-A", "OUTPUT",
		"-p", "tcp",
		"--dport", fmt.Sprintf("%d", hostPort),
		"-j", "DNAT",
		"--to-destination", fmt.Sprintf("%s:%d", containerIP, containerPort),
	)
	if err != nil {
		return fmt.Errorf("añadir regla OUTPUT: %w", err)
	}

	return nil
}

// RemovePortForwarding elimina el port forwarding creado con AddPortForwarding.
func RemovePortForwarding(containerIP string, containerPort, hostPort int) error {
	_ = runIPTables(
		"-t", "nat", "-D", "PREROUTING",
		"-p", "tcp",
		"--dport", fmt.Sprintf("%d", hostPort),
		"-j", "DNAT",
		"--to-destination", fmt.Sprintf("%s:%d", containerIP, containerPort),
	)

	_ = runIPTables(
		"-t", "nat", "-D", "OUTPUT",
		"-p", "tcp",
		"--dport", fmt.Sprintf("%d", hostPort),
		"-j", "DNAT",
		"--to-destination", fmt.Sprintf("%s:%d", containerIP, containerPort),
	)

	return nil
}

// runIPTables ejecuta iptables con los argumentos dados.
func runIPTables(args ...string) error {
	cmd := exec.Command("iptables", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("iptables %v: %w\noutput: %s", args, err, string(out))
	}
	return nil
}
