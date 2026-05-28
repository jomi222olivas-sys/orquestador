// cmd/runtime — CLI del runtime de contenedores (Fase 1)
//
// Uso:
//   sudo ./bin/orq run --rootfs /tmp/rootfs --hostname mi-ctr \
//        --memory 67108864 --cpu 50000 -- /bin/sh
//
// Internamente, cuando el proceso se re-ejecuta dentro de los namespaces,
// llama a 'container-init' en lugar de 'run'.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"orquestador/internal/container"
)

func main() {
	// Punto de entrada del proceso init DENTRO del contenedor.
	// Cuando el runtime crea un proceso con nuevos namespaces, re-ejecuta
	// este mismo binario con "container-init" como primer argumento.
	if len(os.Args) > 1 && os.Args[1] == "container-init" {
		runContainerInit()
		return
	}

	// Punto de entrada normal: CLI del runtime
	runCLI()
}

// runContainerInit corre DENTRO de los nuevos namespaces.
// Es el código que se ejecuta antes del comando del usuario.
func runContainerInit() {
	// El comando real está en os.Args[2:]
	command := os.Args[2:]
	if len(command) == 0 {
		fmt.Fprintln(os.Stderr, "container-init: falta el comando a ejecutar")
		os.Exit(1)
	}

	if err := container.ContainerInit(command); err != nil {
		fmt.Fprintf(os.Stderr, "container-init error: %v\n", err)
		os.Exit(1)
	}
}

// runCLI parsea los argumentos y ejecuta el comando correspondiente.
func runCLI() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "run":
		cmdRun(os.Args[2:])
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Comando desconocido: %s\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

// cmdRun implementa el subcomando 'run'.
func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)

	rootfs   := fs.String("rootfs",   "/tmp/rootfs", "ruta al sistema de archivos raíz del contenedor")
	hostname := fs.String("hostname", "",             "nombre del host dentro del contenedor")
	memory   := fs.Int64("memory",   0,              "límite de RAM en bytes (0=sin límite, ej: 67108864=64MB)")
	cpu      := fs.Int64("cpu",      0,              "cuota de CPU en µs/100ms (0=sin límite, ej: 50000=50%)")
	id       := fs.String("id",      "",             "ID del contenedor (auto-generado si está vacío)")

	// Parsear argumentos hasta "--", el resto es el comando
	var command []string
	dashDashIdx := -1
	for i, arg := range args {
		if arg == "--" {
			dashDashIdx = i
			break
		}
	}

	if dashDashIdx >= 0 {
		command = args[dashDashIdx+1:]
		args = args[:dashDashIdx]
	}

	if err := fs.Parse(args); err != nil {
		log.Fatal(err)
	}

	// El comando puede venir después de los flags sin "--"
	if len(command) == 0 {
		command = fs.Args()
	}

	if len(command) == 0 {
		fmt.Fprintln(os.Stderr, "Error: debes especificar un comando a ejecutar")
		fmt.Fprintln(os.Stderr, "Ejemplo: orq run --rootfs /tmp/rootfs -- /bin/sh")
		os.Exit(1)
	}

	spec := container.Spec{
		ID:       *id,
		RootFS:   *rootfs,
		Command:  command,
		Hostname: *hostname,
		Memory:   *memory,
		CPUQuota: *cpu,
	}

	// Mostrar información antes de iniciar
	fmt.Printf("Iniciando contenedor:\n")
	fmt.Printf("  Rootfs:   %s\n", spec.RootFS)
	fmt.Printf("  Hostname: %s\n", spec.Hostname)
	fmt.Printf("  Comando:  %s\n", strings.Join(spec.Command, " "))
	if spec.Memory > 0 {
		fmt.Printf("  RAM max:  %d MB\n", spec.Memory/(1024*1024))
	}
	if spec.CPUQuota > 0 {
		fmt.Printf("  CPU max:  %.0f%%\n", float64(spec.CPUQuota)/1000)
	}
	fmt.Println()

	c, err := container.Create(spec)
	if err != nil {
		log.Fatalf("Error creando contenedor: %v", err)
	}

	if err := c.Start(); err != nil {
		log.Fatalf("Error iniciando contenedor: %v", err)
	}

	fmt.Printf("Contenedor iniciado: ID=%s, PID=%d\n", c.ID, c.PID)

	// Esperar a que el contenedor termine
	if err := c.Wait(); err != nil {
		// El error de salida es normal (exit code != 0)
		fmt.Fprintf(os.Stderr, "El contenedor terminó con: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`Orquestador — Runtime de contenedores

Uso: orq <comando> [opciones]

Comandos:
  run    Crear y ejecutar un contenedor aislado

Ejemplo:
  # Ejecutar un shell interactivo en Alpine Linux
  sudo ./bin/orq run --rootfs /tmp/rootfs --hostname mi-contenedor \
       --memory 67108864 --cpu 50000 -- /bin/sh

  # Ejecutar un comando y salir
  sudo ./bin/orq run --rootfs /tmp/rootfs -- /bin/echo "Hola desde el contenedor"

Flags de 'run':
  --rootfs   Ruta al sistema de archivos raíz (default: /tmp/rootfs)
  --hostname Hostname del contenedor
  --memory   Límite de RAM en bytes (0=sin límite)
               64 MB = 67108864
               128 MB = 134217728
               256 MB = 268435456
  --cpu      Cuota de CPU en µs/período-100ms (0=sin límite)
               50% = 50000
               100% = 100000
               200% (2 cores) = 200000
  --id       ID del contenedor (auto-generado por defecto)

IMPORTANTE: Este comando requiere privilegios de root (sudo).
`)
}
