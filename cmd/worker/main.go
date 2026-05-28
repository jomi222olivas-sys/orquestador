// cmd/worker — Nodo Worker del cluster (Fases 1, 2, 3, 4)
//
// El worker hace dos cosas:
//   1. Ejecuta los contenedores que el master le asigna
//   2. Envía heartbeats al master para reportar su estado
//
// Uso:
//   sudo ./bin/worker --id worker1 --port 9091 --master http://localhost:8080
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"sync"
	"time"

	"orquestador/internal/api"
	"orquestador/internal/container"
	"orquestador/internal/health"
	"orquestador/internal/network"
)

// workerState mantiene el estado local del worker.
type workerState struct {
	mu         sync.Mutex
	containers map[string]*container.Container // containerID → Container
	nodeID     string
}

func (ws *workerState) add(id string, c *container.Container) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.containers[id] = c
}

func (ws *workerState) remove(id string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	delete(ws.containers, id)
}

func (ws *workerState) containerIDs() []string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ids := make([]string, 0, len(ws.containers))
	for id := range ws.containers {
		ids = append(ids, id)
	}
	return ids
}

func main() {
	id         := flag.String("id",      "worker1",             "ID único del nodo worker")
	port       := flag.Int("port",       9091,                  "Puerto del worker (para diagnóstico)")
	masterAddr := flag.String("master",  "http://localhost:8080", "Dirección del master")
	flag.Parse()

	if *id == "" {
		fmt.Fprintln(os.Stderr, "Error: --id es obligatorio")
		flag.Usage()
		os.Exit(1)
	}

	log.Printf("=== Orquestador Worker ===")
	log.Printf("ID:     %s", *id)
	log.Printf("Puerto: %d", *port)
	log.Printf("Master: %s", *masterAddr)
	log.Println()

	// Contexto con cancelación
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		log.Println("\n[Worker] Recibida señal de apagado...")
		cancel()
	}()

	// --- Estado del worker ---
	ws := &workerState{
		containers: make(map[string]*container.Container),
		nodeID:     *id,
	}

	// --- Fase 2: Configurar la red virtual ---
	netManager, err := network.NewNetworkManager()
	if err != nil {
		log.Fatalf("[Worker] Error creando NetworkManager: %v", err)
	}

	log.Println("[Worker] Configurando red virtual...")
	if err := netManager.Setup(); err != nil {
		log.Printf("[Worker] Advertencia: error configurando red (¿permiso de root?): %v", err)
		// No es fatal en desarrollo: continuamos sin red virtual
	} else {
		defer netManager.Teardown()
		log.Println("[Worker] Red virtual lista")
	}

	// --- Fase 3: Registrarse con el master ---
	masterClient := api.NewClient(*masterAddr, *id)

	log.Printf("[Worker] Registrándose con master en %s...", *masterAddr)
	regReq := api.RegisterRequest{
		NodeID:          *id,
		Address:         fmt.Sprintf("localhost:%d", *port),
		TotalMemory:     getTotalMemory(),
		AvailableMemory: getTotalMemory(), // todo disponible al inicio
		CPUCores:        runtime.NumCPU(),
	}

	// Intentar registrarse con reintentos
	var regErr error
	for attempt := 1; attempt <= 5; attempt++ {
		_, regErr = masterClient.Register(regReq)
		if regErr == nil {
			break
		}
		log.Printf("[Worker] Intento %d/5 fallido: %v. Reintentando en 3s...", attempt, regErr)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	if regErr != nil {
		log.Printf("[Worker] No se pudo registrar con el master: %v", regErr)
		log.Println("[Worker] Continuando en modo standalone (sin master)...")
	} else {
		log.Println("[Worker] Registrado exitosamente en el cluster")
	}

	// --- Fase 4: Iniciar el heartbeat sender ---
	hbSender := health.NewHeartbeatSender(*id, *masterAddr, func() api.HeartbeatRequest {
		return api.HeartbeatRequest{
			NodeID:          *id,
			AvailableMemory: getAvailableMemory(),
			Containers:      ws.containerIDs(),
		}
	})

	// Registrar el callback para procesar acciones del master (run/stop container)
	hbSender.OnAction(func(action api.Action) {
		switch action.Type {
		case api.ActionRunContainer:
			if action.ContainerSpec == nil {
				log.Printf("[Worker] Acción RunContainer sin spec para %s, ignorando", action.ContainerID)
				return
			}
			go executeContainer(action.ContainerSpec, ws, netManager)
		case api.ActionStopContainer:
			ws.mu.Lock()
			c, ok := ws.containers[action.ContainerID]
			ws.mu.Unlock()
			if ok {
				log.Printf("[Worker] Deteniendo contenedor %s por orden del master", action.ContainerID)
				_ = c.Stop()
			}
		}
	})

	go hbSender.Start(ctx)

	// --- Loop principal: esperar órdenes del master ---
	log.Printf("[Worker] Listo. Ejecutando contenedores según órdenes del master...")
	<-ctx.Done()

	// Limpiar: detener todos los contenedores activos
	log.Println("[Worker] Deteniendo contenedores activos...")
	ws.mu.Lock()
	for id, c := range ws.containers {
		log.Printf("[Worker] Deteniendo contenedor %s...", id)
		_ = c.Stop()
	}
	ws.mu.Unlock()

	log.Println("[Worker] Apagado completo")
}

// executeContainer crea y ejecuta un contenedor según la spec del master.
func executeContainer(spec *api.Container, ws *workerState, netManager *network.NetworkManager) {
	log.Printf("[Worker] Ejecutando contenedor %s (imagen: %s)", spec.ID, spec.Image)

	cSpec := container.Spec{
		ID:       spec.ID,
		RootFS:   spec.Image,
		Command:  spec.Command,
		Hostname: spec.ID,
		Memory:   spec.Memory,
		CPUQuota: spec.CPU,
	}

	c, err := container.Create(cSpec)
	if err != nil {
		log.Printf("[Worker] Error creando contenedor %s: %v", spec.ID, err)
		return
	}

	if err := c.Start(); err != nil {
		log.Printf("[Worker] Error iniciando contenedor %s: %v", spec.ID, err)
		return
	}

	ws.add(spec.ID, c)
	log.Printf("[Worker] Contenedor %s iniciado (PID host: %d)", spec.ID, c.PID)

	// Conectar a la red virtual
	if netManager != nil {
		nsPath := network.GetContainerNetNSPath(c.PID)
		ip, err := netManager.ConnectContainer(spec.ID, nsPath)
		if err != nil {
			log.Printf("[Worker] Advertencia: no se pudo conectar %s a la red: %v", spec.ID, err)
		} else {
			log.Printf("[Worker] Contenedor %s conectado a la red con IP %s", spec.ID, ip)
		}
	}

	// Esperar a que el contenedor termine en background
	go func() {
		_ = c.Wait()
		ws.remove(spec.ID)
		if netManager != nil {
			_ = netManager.DisconnectContainer(spec.ID)
		}
		log.Printf("[Worker] Contenedor %s terminó", spec.ID)
	}()
}

// getTotalMemory devuelve la RAM total del sistema en bytes.
func getTotalMemory() int64 {
	// Leer de /proc/meminfo
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 1 * 1024 * 1024 * 1024 // 1 GB por defecto
	}

	var totalKB int64
	for _, line := range splitLines(string(data)) {
		var key string
		var val int64
		if n, _ := fmt.Sscanf(line, "%s %d kB", &key, &val); n == 2 && key == "MemTotal:" {
			totalKB = val
			break
		}
	}

	return totalKB * 1024
}

// getAvailableMemory devuelve la RAM disponible del sistema en bytes.
func getAvailableMemory() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 512 * 1024 * 1024 // 512 MB por defecto
	}

	var availKB int64
	for _, line := range splitLines(string(data)) {
		var key string
		var val int64
		if n, _ := fmt.Sscanf(line, "%s %d kB", &key, &val); n == 2 && key == "MemAvailable:" {
			availKB = val
			break
		}
	}

	return availKB * 1024
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
