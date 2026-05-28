// cmd/master — Nodo Maestro del cluster (Fases 3 y 4)
//
// El master es el "cerebro" del cluster. Hace tres cosas:
//   1. Acepta peticiones HTTP de operadores y workers
//   2. Usa Raft para mantener el estado consistente con otros masters
//   3. Vigila la salud de los workers y reprograma contenedores si fallan
//
// Uso:
//   # Master único (sin Raft multi-nodo)
//   sudo ./bin/master --id master1 --port 8080
//
//   # Cluster Raft de 3 masters
//   sudo ./bin/master --id master1 --port 8080 --raft-port 8180 \
//        --peers "localhost:8181,localhost:8182"
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"orquestador/internal/api"
	"orquestador/internal/cluster"
	"orquestador/internal/health"
	"orquestador/internal/raft"
)

func main() {
	// Flags de configuración
	id       := flag.String("id",        "master1",    "ID único del nodo master")
	port     := flag.Int("port",         8080,         "Puerto HTTP de la API")
	raftPort := flag.Int("raft-port",    0,            "Puerto para Raft RPC (0=usar port+100)")
	peers    := flag.String("peers",     "",           "Peers Raft separados por coma (ej: localhost:8181)")
	flag.Parse()

	if *id == "" {
		fmt.Fprintln(os.Stderr, "Error: --id es obligatorio")
		flag.Usage()
		os.Exit(1)
	}

	if *raftPort == 0 {
		*raftPort = *port + 100
	}

	// Parsear peers de Raft
	var raftPeers []string
	if *peers != "" {
		for _, p := range strings.Split(*peers, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				raftPeers = append(raftPeers, p)
			}
		}
	}

	log.Printf("=== Orquestador Master ===")
	log.Printf("ID:         %s", *id)
	log.Printf("API:        :%d", *port)
	log.Printf("Raft:       :%d", *raftPort)
	log.Printf("Peers Raft: %v", raftPeers)
	log.Println()

	// Contexto con cancelación (ctrl+c)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Capturar señales de terminación para un apagado limpio
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		log.Println("\n[Master] Recibida señal de apagado, cerrando...")
		cancel()
	}()

	// --- Inicializar componentes ---

	// 1. Nodo Raft (consenso distribuido)
	raftAddr := fmt.Sprintf("localhost:%d", *raftPort)
	raftNode := raft.NewNode(raftAddr, raftPeers)

	// 2. Scheduler (planificador de contenedores)
	scheduler := cluster.NewScheduler()

	// 3. Store distribuido (estado del cluster via Raft)
	store := cluster.NewStore(raftNode, scheduler)

	// 4. Watchdog (detector de fallos de nodos)
	watchdog := health.NewWatchdog(store, scheduler)

	// Configurar reprogramación automática cuando un nodo muere
	watchdog.OnReschedule(func(deadNodeID string, containers []*api.Container) {
		rescheduleContainers(deadNodeID, containers, scheduler, store)
	})

	// 5. Servidor HTTP
	apiServer := api.NewServer(api.ServerConfig{
		MasterID:          *id,
		Store:             store,
		Scheduler:         scheduler,
		Watchdog:          watchdog,
		ScheduleContainer: nil, // el master no ejecuta contenedores directamente
	})

	// Registrar handlers de Raft en el mismo servidor HTTP
	// (simplificación: Raft y la API comparten puerto)

	// --- Iniciar servicios ---

	// Iniciar el watchdog en background
	go watchdog.Start(ctx)

	// Iniciar el servidor HTTP (bloquea hasta que ctx se cancele)
	apiAddr := fmt.Sprintf(":%d", *port)
	if err := apiServer.Start(ctx, apiAddr); err != nil {
		log.Fatalf("[Master] Error en servidor HTTP: %v", err)
	}

	log.Println("[Master] Apagado completo")
}

// rescheduleContainers reprograma los contenedores de un nodo muerto
// en los nodos sobrevivientes.
func rescheduleContainers(deadNodeID string, containers []*api.Container,
	scheduler *cluster.Scheduler, store *cluster.Store) {

	log.Printf("[Reschedule] Reprogramando %d contenedor(es) del nodo muerto %s",
		len(containers), deadNodeID)

	for _, c := range containers {
		// Eliminar el contenedor del nodo muerto del estado
		_ = store.RemoveContainer(c.ID)

		// Intentar programar en otro nodo
		req := &api.ScheduleRequest{
			Image:    c.Image,
			Command:  c.Command,
			Replicas: 1,
			Memory:   c.Memory,
			CPU:      c.CPU,
		}

		nodeID, err := scheduler.Schedule(req)
		if err != nil {
			log.Printf("[Reschedule] No se pudo reprogramar %s: %v", c.ID, err)
			continue
		}

		// Crear nuevo contenedor en el nodo elegido
		newContainer := &api.Container{
			ID:        fmt.Sprintf("rescheduled-%s-%d", c.ID[:8], time.Now().UnixNano()),
			Image:     c.Image,
			Command:   c.Command,
			Status:    api.ContainerStatusPending,
			NodeID:    nodeID,
			Memory:    c.Memory,
			CPU:       c.CPU,
			CreatedAt: time.Now(),
		}

		if err := store.AddContainer(newContainer); err != nil {
			log.Printf("[Reschedule] Error registrando contenedor reprogramado: %v", err)
			continue
		}

		log.Printf("[Reschedule] ✅ Contenedor %s reprogramado en nodo %s (nuevo ID: %s)",
			c.ID, nodeID, newContainer.ID)
	}
}
