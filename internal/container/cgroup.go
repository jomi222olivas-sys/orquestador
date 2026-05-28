package container

// cgroup v2 — Control Groups versión 2
//
// Los cgroups son la segunda gran primitiva de los contenedores (junto con
// los namespaces). Mientras los namespaces controlan lo que un proceso
// puede VER, los cgroups controlan lo que puede USAR.
//
// En cgroups v2 (la versión moderna, también llamada "cgroupfs unificado"),
// todo el árbol de cgroups vive bajo /sys/fs/cgroup/.
//
// Para crear un cgroup para nuestro contenedor:
//
//   1. Crear un directorio en /sys/fs/cgroup/<nombre>/
//      → El kernel automáticamente crea archivos de control dentro
//
//   2. Escribir límites en los archivos de control:
//      → memory.max    : límite de RAM (bytes o "max" para sin límite)
//      → cpu.max       : "quota periodo" (ej: "50000 100000" = 50% CPU)
//
//   3. Escribir el PID del proceso en cgroup.procs
//      → El proceso y todos sus hijos quedan sujetos a los límites
//
// El kernel impone los límites en tiempo real. Si el proceso intenta usar
// más RAM de la permitida, el kernel lo mata con OOMKill.

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// cgroupBasePath es la raíz del sistema de cgroups v2.
const cgroupBasePath = "/sys/fs/cgroup"

// CgroupConfig define los límites de recursos para un contenedor.
type CgroupConfig struct {
	// ID es el nombre del cgroup (usamos el ID del contenedor).
	ID string

	// Memory es el límite de RAM en bytes.
	// 0 significa sin límite.
	// Ejemplo: 67108864 = 64 MB
	Memory int64

	// CPU es la cuota de CPU en microsegundos por período de 100ms.
	// 0 significa sin límite.
	// Ejemplos:
	//   50000  → 50% de un núcleo
	//   100000 → 100% de un núcleo (1 CPU completa)
	//   200000 → 200% de un núcleo (equivale a 2 CPUs)
	CPU int64
}

// CreateCgroup crea un nuevo cgroup v2 con los límites especificados.
// Debe llamarse ANTES de iniciar el proceso del contenedor.
func CreateCgroup(cfg CgroupConfig) error {
	cgroupPath := filepath.Join(cgroupBasePath, cfg.ID)

	// Crear el directorio del cgroup.
	// El kernel crea automáticamente todos los archivos de control dentro.
	if err := os.MkdirAll(cgroupPath, 0755); err != nil {
		return fmt.Errorf("crear directorio cgroup en %s: %w", cgroupPath, err)
	}

	// Configurar límite de memoria
	if cfg.Memory > 0 {
		// memory.max: límite de memoria física
		memFile := filepath.Join(cgroupPath, "memory.max")
		if err := writeFile(memFile, strconv.FormatInt(cfg.Memory, 10)); err != nil {
			return fmt.Errorf("escribir memory.max: %w", err)
		}

		// memory.swap.max = 0: deshabilitar el uso de swap.
		// Sin esto, el proceso podría usar swap y el límite de RAM sería engañoso.
		swapFile := filepath.Join(cgroupPath, "memory.swap.max")
		_ = writeFile(swapFile, "0") // no fatal: algunos kernels no lo soportan
	}

	// Configurar límite de CPU
	if cfg.CPU > 0 {
		// cpu.max tiene el formato: "<quota> <periodo>"
		// Ambos valores están en microsegundos.
		// El periodo estándar es 100000 µs (100ms).
		//
		// Ejemplo: "50000 100000" significa que en cada ventana de 100ms,
		// el cgroup puede usar hasta 50ms de CPU = 50% de un núcleo.
		cpuFile := filepath.Join(cgroupPath, "cpu.max")
		cpuValue := fmt.Sprintf("%d 100000", cfg.CPU)
		if err := writeFile(cpuFile, cpuValue); err != nil {
			return fmt.Errorf("escribir cpu.max: %w", err)
		}
	}

	return nil
}

// AddProcessToCgroup añade un proceso en ejecución (por su PID) al cgroup.
// Desde este momento, el proceso queda sujeto a los límites del cgroup.
//
// Esta operación es atómica: el kernel mueve el proceso al cgroup
// sin interrumpir su ejecución.
func AddProcessToCgroup(cgroupID string, pid int) error {
	procsFile := filepath.Join(cgroupBasePath, cgroupID, "cgroup.procs")
	return writeFile(procsFile, strconv.Itoa(pid))
}

// DeleteCgroup elimina el cgroup de un contenedor terminado.
// IMPORTANTE: el cgroup debe estar vacío (sin procesos) antes de eliminarlo.
// Si hay procesos, el kernel rechazará la operación.
func DeleteCgroup(cgroupID string) error {
	cgroupPath := filepath.Join(cgroupBasePath, cgroupID)

	// os.Remove elimina el directorio. Solo funciona si está vacío.
	if err := os.Remove(cgroupPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("eliminar cgroup %s: %w", cgroupPath, err)
	}
	return nil
}

// CgroupStats contiene estadísticas de uso de recursos de un cgroup.
type CgroupStats struct {
	MemoryUsageMB float64 // uso actual de RAM en MB
	MemoryLimitMB float64 // límite de RAM en MB (-1 si no hay límite)
	CPUUsageSecs  float64 // tiempo total de CPU consumido en segundos
	NrProcesses   int     // número de procesos en el cgroup
}

// ReadStats lee las estadísticas de uso de un cgroup.
// Útil para el scheduler y para monitoreo.
func ReadStats(cgroupID string) (*CgroupStats, error) {
	cgroupPath := filepath.Join(cgroupBasePath, cgroupID)
	stats := &CgroupStats{MemoryLimitMB: -1}

	// Leer uso actual de memoria
	if data, err := readFile(filepath.Join(cgroupPath, "memory.current")); err == nil {
		if val, err := strconv.ParseInt(data, 10, 64); err == nil {
			stats.MemoryUsageMB = float64(val) / (1024 * 1024)
		}
	}

	// Leer límite de memoria
	if data, err := readFile(filepath.Join(cgroupPath, "memory.max")); err == nil {
		if data == "max" {
			stats.MemoryLimitMB = -1
		} else if val, err := strconv.ParseInt(data, 10, 64); err == nil {
			stats.MemoryLimitMB = float64(val) / (1024 * 1024)
		}
	}

	// Leer uso de CPU (en microsegundos → convertir a segundos)
	if data, err := readFile(filepath.Join(cgroupPath, "cpu.stat")); err == nil {
		for _, line := range strings.Split(data, "\n") {
			if strings.HasPrefix(line, "usage_usec ") {
				parts := strings.Fields(line)
				if len(parts) == 2 {
					if val, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
						stats.CPUUsageSecs = float64(val) / 1e6
					}
				}
			}
		}
	}

	// Contar procesos en el cgroup
	if data, err := readFile(filepath.Join(cgroupPath, "cgroup.procs")); err == nil {
		pids := strings.Fields(data)
		stats.NrProcesses = len(pids)
	}

	return stats, nil
}

// writeFile escribe contenido en un archivo del cgroupfs.
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0644)
}

// readFile lee contenido de un archivo del cgroupfs y lo devuelve sin espacios finales.
func readFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
