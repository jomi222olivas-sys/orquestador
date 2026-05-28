// Package container implementa el runtime de contenedores — Fase 1.
//
// Un "contenedor" no es más que un proceso Linux al que se le engaña para que
// piense que está solo en el sistema. Esto se logra con dos primitivas del
// kernel Linux:
//
//  1. Namespaces: aíslan la "vista" que el proceso tiene del sistema
//     (red, procesos, sistema de archivos, hostname, etc.)
//
//  2. cgroups (control groups): limitan cuántos recursos puede consumir
//     (RAM, CPU, I/O de disco, etc.)
package container

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Container representa un contenedor en ejecución.
type Container struct {
	ID       string
	Spec     Spec
	PID      int    // PID del proceso principal dentro del contenedor (desde la perspectiva del host)
	Status   string // "created" | "running" | "stopped" | "failed"
	StartedAt time.Time
	StoppedAt time.Time

	cmd *exec.Cmd
}

// Spec define la configuración de un contenedor.
type Spec struct {
	ID       string   // identificador único
	RootFS   string   // ruta al sistema de archivos raíz del contenedor
	Command  []string // comando a ejecutar (ej. ["/bin/sh", "-c", "echo hola"])
	Hostname string   // nombre del host dentro del contenedor
	Memory   int64    // límite de RAM en bytes (0 = sin límite)
	CPUQuota int64    // cuota de CPU en microsegundos/100ms (50000 = 50% de 1 núcleo)
	NetNS    string   // ruta al network namespace a usar (vacío = crear nuevo)
}

// Create prepara un contenedor pero NO lo inicia.
// Configura los cgroups y construye el comando con los flags de namespace.
func Create(spec Spec) (*Container, error) {
	if spec.ID == "" {
		spec.ID = fmt.Sprintf("ctr-%d", time.Now().UnixNano())
	}
	if spec.Hostname == "" {
		spec.Hostname = spec.ID
	}

	// Fase 1a: Crear el cgroup para limitar recursos ANTES de iniciar el proceso.
	// Así, en el momento en que el proceso nace, ya tiene sus límites aplicados.
	cgroupCfg := CgroupConfig{
		ID:     spec.ID,
		Memory: spec.Memory,
		CPU:    spec.CPUQuota,
	}
	if err := CreateCgroup(cgroupCfg); err != nil {
		// En algunos entornos (WSL2, contenedores sin privilegios) los cgroups
		// pueden no estar disponibles. El contenedor sigue funcionando con
		// aislamiento de namespace, pero sin límites de CPU/RAM.
		fmt.Fprintf(os.Stderr, "[runtime] Advertencia: cgroup no disponible (%v); continuando sin límites de recursos\n", err)
	}

	// Fase 1b: Preparar el proceso con flags de namespace.
	// /proc/self/exe apunta al binario que está corriendo actualmente.
	// Lo re-ejecutamos pasándole "container-init" como primer argumento.
	// Esto es el patrón estándar: el mismo binario hace de "runtime" Y de
	// proceso init dentro del contenedor (como lo hace 'runc').
	args := append([]string{"container-init"}, spec.Command...)
	cmd := exec.Command("/proc/self/exe", args...)

	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Variables de entorno que le pasamos al proceso init dentro del contenedor
	cmd.Env = []string{
		"CONTAINER_ID=" + spec.ID,
		"CONTAINER_ROOTFS=" + spec.RootFS,
		"CONTAINER_HOSTNAME=" + spec.Hostname,
		"CONTAINER_NETNS=" + spec.NetNS,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=xterm",
		"HOME=/root",
	}

	// Fase 1c: Configurar los namespaces.
	// Cada flag CLONE_NEW* le pide al kernel que cree un namespace nuevo y
	// ponga el proceso hijo dentro de él. El proceso padre (nosotros) sigue
	// en los namespaces originales del sistema.
	cmd.SysProcAttr = buildSysProcAttr(spec)

	c := &Container{
		ID:     spec.ID,
		Spec:   spec,
		Status: "created",
		cmd:    cmd,
	}

	return c, nil
}

// Start inicia el proceso del contenedor.
func (c *Container) Start() error {
	if c.Status != "created" {
		return fmt.Errorf("el contenedor %s no está en estado 'created' (estado actual: %s)", c.ID, c.Status)
	}

	if err := c.cmd.Start(); err != nil {
		_ = DeleteCgroup(c.ID)
		c.Status = "failed"
		return fmt.Errorf("iniciar proceso: %w", err)
	}

	c.PID = c.cmd.Process.Pid
	c.Status = "running"
	c.StartedAt = time.Now()

	// Añadir el proceso al cgroup que creamos antes.
	// Ahora el kernel empezará a aplicar los límites de RAM y CPU.
	if err := AddProcessToCgroup(c.ID, c.PID); err != nil {
		// No es fatal: el contenedor ya está corriendo, solo sin límites
		fmt.Fprintf(os.Stderr, "advertencia: no se pudo añadir PID %d al cgroup: %v\n", c.PID, err)
	}

	// Esperar al proceso en background para limpiar cuando termine
	go func() {
		_ = c.cmd.Wait()
		c.Status = "stopped"
		c.StoppedAt = time.Now()
		_ = DeleteCgroup(c.ID)
	}()

	return nil
}

// Run crea e inicia el contenedor en una sola llamada.
func Run(spec Spec) (*Container, error) {
	c, err := Create(spec)
	if err != nil {
		return nil, err
	}
	return c, c.Start()
}

// Wait bloquea hasta que el proceso del contenedor termine.
func (c *Container) Wait() error {
	return c.cmd.Wait()
}

// Stop envía SIGTERM al proceso principal del contenedor.
// Si no termina en 10 segundos, envía SIGKILL.
func (c *Container) Stop() error {
	if c.Status != "running" {
		return nil
	}
	if c.cmd.Process == nil {
		return nil
	}

	// SIGTERM: pide al proceso que termine limpiamente
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return c.cmd.Process.Kill()
	}

	// Dar 10 segundos para que termine
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()

	select {
	case <-done:
		return nil
	case <-time.After(10 * time.Second):
		return c.cmd.Process.Kill()
	}
}

// Destroy detiene el contenedor y elimina todos sus recursos.
func (c *Container) Destroy() error {
	_ = c.Stop()

	cgroupPath := filepath.Join(cgroupBasePath, c.ID)
	if err := os.RemoveAll(cgroupPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("eliminar cgroup: %w", err)
	}

	c.Status = "destroyed"
	return nil
}
