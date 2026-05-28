package container

// Este archivo implementa el concepto central de los contenedores:
// NAMESPACES DE LINUX.
//
// Un namespace es una abstracción del kernel que envuelve un recurso global
// del sistema de forma que cada proceso dentro del namespace parece tener su
// propia instancia privada de ese recurso.
//
// Tipos de namespaces que usamos:
//
//   CLONE_NEWUTS   — UTS namespace
//     El proceso puede tener su propio hostname y domainname.
//     Cuando el contenedor hace `hostname mi-app`, no afecta al host.
//
//   CLONE_NEWPID   — PID namespace
//     El proceso ve su propio árbol de procesos. El primer proceso del
//     contenedor es PID 1, aunque desde el host sea PID 12345.
//     Si PID 1 muere, el kernel mata todos los demás procesos del namespace.
//
//   CLONE_NEWNS    — Mount namespace (NS = "namespaces" original)
//     El proceso tiene su propia tabla de montajes. Podemos hacer pivot_root
//     para cambiar el "/" del contenedor sin afectar al host.
//
//   CLONE_NEWNET   — Network namespace
//     El proceso tiene sus propias interfaces de red, tablas de rutas,
//     puertos, etc. Esto es lo que permite que dos contenedores en el mismo
//     host escuchen en el puerto 80 sin conflicto.
//
//   CLONE_NEWIPC   — IPC namespace
//     Aísla colas de mensajes POSIX y semáforos System V.
//
// ¿Por qué re-ejecutamos el mismo binario?
//
//   El problema es que Go ejecuta múltiples goroutines y configura su runtime
//   ANTES de que podamos llamar a setns() para entrar en namespaces.
//   La solución estándar (usada por containerd, Docker, runc) es:
//
//     1. El proceso padre crea el hijo con CLONE_NEW* flags.
//     2. El hijo hereda los nuevos namespaces.
//     3. El hijo re-ejecuta el mismo binario con un argumento especial
//        ("container-init") para que sepa que debe configurar el contenedor.
//
//   Esto garantiza que la lógica de inicialización del contenedor corre
//   DENTRO de los namespaces, antes de que Go lance sus goroutines.

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// buildSysProcAttr construye el SysProcAttr que le dice al kernel qué
// namespaces nuevos crear para el proceso hijo.
func buildSysProcAttr(spec Spec) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{
		// Cloneflags: es el equivalente en Go de pasar flags al syscall clone(2).
		// Cada bit activa un namespace diferente.
		Cloneflags: syscall.CLONE_NEWUTS | // hostname independiente
			syscall.CLONE_NEWPID | // árbol de procesos independiente
			syscall.CLONE_NEWNS | // tabla de montajes independiente
			syscall.CLONE_NEWNET | // red independiente
			syscall.CLONE_NEWIPC, // IPC independiente

		// Pdeathsig: señal que recibe el hijo si el padre muere.
		// Evita procesos huérfanos si el runtime se cae inesperadamente.
		Pdeathsig: syscall.SIGKILL,
	}

	return attr
}

// ContainerInit es el punto de entrada del proceso que corre DENTRO de los
// namespaces. Es llamado cuando el binario se re-ejecuta con "container-init".
//
// En este punto:
//   - Ya estamos dentro de los namespaces nuevos (UTS, PID, mount, net, IPC)
//   - Pero aún NO hemos cambiado el sistema de archivos raíz
//   - Somos el proceso que se convertirá en PID 1 del contenedor
func ContainerInit(command []string) error {
	// Leer la configuración del contenedor de las variables de entorno
	// (pasadas por el proceso padre en runtime.go)
	id := os.Getenv("CONTAINER_ID")
	rootfs := os.Getenv("CONTAINER_ROOTFS")
	hostname := os.Getenv("CONTAINER_HOSTNAME")

	if rootfs == "" {
		return fmt.Errorf("CONTAINER_ROOTFS no está definido")
	}

	// Paso 1: Configurar el hostname.
	// Estamos en un UTS namespace nuevo, así que esto solo afecta al contenedor.
	if hostname == "" {
		hostname = id
	}
	if err := unix.Sethostname([]byte(hostname)); err != nil {
		return fmt.Errorf("sethostname: %w", err)
	}

	// Paso 2: Cambiar el sistema de archivos raíz al rootfs del contenedor.
	// Esto hace que el contenedor "vea" solo su propio árbol de directorios.
	if err := SetupRootFS(rootfs); err != nil {
		return fmt.Errorf("setup rootfs: %w", err)
	}

	// Paso 3: Montar sistemas de archivos virtuales esenciales.
	// /proc, /sys y /dev no son archivos reales en el rootfs; son
	// "vistas" del kernel que hay que montar explícitamente.
	if err := mountEssentials(); err != nil {
		return fmt.Errorf("montar esenciales: %w", err)
	}

	// Paso 4: Ejecutar el comando del usuario.
	// syscall.Exec reemplaza el proceso actual con el nuevo comando
	// (usando el syscall execve(2)). No crea un proceso hijo.
	// El contenedor ahora ES el comando solicitado.
	path, err := lookupPath(command[0])
	if err != nil {
		return fmt.Errorf("comando no encontrado '%s': %w", command[0], err)
	}

	return syscall.Exec(path, command, os.Environ())
}

// mountEssentials monta los sistemas de archivos virtuales del kernel
// que todo proceso Linux espera encontrar en /proc, /sys y /dev.
func mountEssentials() error {
	type mountSpec struct {
		source string
		target string
		fstype string
		flags  uintptr
		data   string
	}

	mounts := []mountSpec{
		// /proc: información sobre procesos, CPU, memoria, etc.
		// Sin esto, comandos como `ps`, `top` o `cat /proc/cpuinfo` no funcionan.
		{
			source: "proc",
			target: "/proc",
			fstype: "proc",
			flags:  syscall.MS_NOEXEC | syscall.MS_NOSUID | syscall.MS_NODEV,
		},
		// /sys: interfaz con el kernel para dispositivos y subsistemas
		{
			source: "sys",
			target: "/sys",
			fstype: "sysfs",
			flags:  syscall.MS_NOEXEC | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_RDONLY,
		},
		// /dev: dispositivos virtuales (null, zero, random, tty, etc.)
		{
			source: "tmpfs",
			target: "/dev",
			fstype: "tmpfs",
			flags:  syscall.MS_NOSUID | syscall.MS_STRICTATIME,
			data:   "mode=755",
		},
	}

	for _, m := range mounts {
		if err := os.MkdirAll(m.target, 0755); err != nil {
			return fmt.Errorf("mkdir %s: %w", m.target, err)
		}
		if err := syscall.Mount(m.source, m.target, m.fstype, m.flags, m.data); err != nil {
			return fmt.Errorf("mount %s: %w", m.target, err)
		}
	}

	// Crear dispositivos esenciales en /dev
	// Mkdev(major, minor): el kernel usa major para saber qué driver usar
	// y minor para identificar el dispositivo específico.
	devs := []struct {
		path  string
		major uint32
		minor uint32
		mode  uint32
	}{
		{"/dev/null", 1, 3, 0666},    // descarta todo lo que se escribe
		{"/dev/zero", 1, 5, 0666},    // devuelve ceros infinitos al leer
		{"/dev/random", 1, 8, 0444},  // números pseudoaleatorios
		{"/dev/urandom", 1, 9, 0444}, // números pseudoaleatorios (no bloquea)
	}

	for _, d := range devs {
		dev := unix.Mkdev(d.major, d.minor)
		// Mknod crea un archivo especial de dispositivo
		if err := unix.Mknod(d.path, unix.S_IFCHR|d.mode, int(dev)); err != nil {
			if !os.IsExist(err) {
				// No es fatal: puede fallar sin CAP_MKNOD
				fmt.Fprintf(os.Stderr, "advertencia: no se pudo crear %s: %v\n", d.path, err)
			}
		}
	}

	// Symlinks estándar que muchos programas esperan
	_ = os.Symlink("/proc/self/fd/0", "/dev/stdin")
	_ = os.Symlink("/proc/self/fd/1", "/dev/stdout")
	_ = os.Symlink("/proc/self/fd/2", "/dev/stderr")
	_ = os.Symlink("/proc/self/fd", "/dev/fd")

	return nil
}

// lookupPath busca el ejecutable en el PATH del contenedor.
func lookupPath(name string) (string, error) {
	// Si ya es una ruta absoluta o relativa, usarla directamente
	if len(name) > 0 && (name[0] == '/' || name[0] == '.') {
		return name, nil
	}

	paths := []string{
		"/usr/local/sbin", "/usr/local/bin",
		"/usr/sbin", "/usr/bin",
		"/sbin", "/bin",
	}

	for _, dir := range paths {
		full := dir + "/" + name
		if _, err := os.Stat(full); err == nil {
			return full, nil
		}
	}

	return "", fmt.Errorf("no encontrado en PATH")
}
