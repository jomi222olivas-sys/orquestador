#!/bin/bash
# scripts/demo.sh
#
# Demo automático del cluster completo (Fases 1-4).
# Inicia 1 master + 2 workers, programa contenedores,
# simula un fallo de nodo y observa la recuperación automática.
#
# Uso: sudo ./scripts/demo.sh

set -e

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
NC='\033[0m'

log()   { echo -e "${GREEN}[+]${NC} $1"; }
info()  { echo -e "${CYAN}[i]${NC} $1"; }
warn()  { echo -e "${YELLOW}[!]${NC} $1"; }
step()  { echo -e "\n${BLUE}▶ PASO $1${NC}"; }

BIN_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/bin"
MASTER_PID=""
WORKER1_PID=""
WORKER2_PID=""

cleanup() {
    echo ""
    warn "Limpiando procesos..."
    [[ -n "$MASTER_PID"  ]] && kill "$MASTER_PID"  2>/dev/null || true
    [[ -n "$WORKER1_PID" ]] && kill "$WORKER1_PID" 2>/dev/null || true
    [[ -n "$WORKER2_PID" ]] && kill "$WORKER2_PID" 2>/dev/null || true
    echo "Demo terminado."
}
trap cleanup EXIT

# Verificar que los binarios existen
for bin in master worker; do
    if [[ ! -f "${BIN_DIR}/${bin}" ]]; then
        echo "Error: ${BIN_DIR}/${bin} no encontrado. Ejecuta 'make build' primero."
        exit 1
    fi
done

echo ""
echo -e "${BLUE}╔══════════════════════════════════════════════╗${NC}"
echo -e "${BLUE}║   DEMO: Orquestador de Contenedores          ║${NC}"
echo -e "${BLUE}║   Fases 1 + 2 + 3 + 4                       ║${NC}"
echo -e "${BLUE}╚══════════════════════════════════════════════╝${NC}"
echo ""

# ─────────────────────────────────────────────────────────
step "1: Iniciando nodo MASTER en puerto 8080"
# ─────────────────────────────────────────────────────────

sudo "${BIN_DIR}/master" \
    --id master1 \
    --port 8080 \
    > /tmp/master.log 2>&1 &
MASTER_PID=$!
log "Master iniciado (PID: $MASTER_PID, log: /tmp/master.log)"
sleep 2

# Verificar que el master está activo
if ! curl -sf http://localhost:8080/api/health > /dev/null; then
    echo "Error: el master no responde. Ver /tmp/master.log"
    cat /tmp/master.log
    exit 1
fi
log "Master respondiendo ✓"

# ─────────────────────────────────────────────────────────
step "2: Iniciando WORKER 1 (puerto 9091, 2 GB simulados)"
# ─────────────────────────────────────────────────────────

sudo "${BIN_DIR}/worker" \
    --id worker1 \
    --port 9091 \
    --master http://localhost:8080 \
    > /tmp/worker1.log 2>&1 &
WORKER1_PID=$!
log "Worker 1 iniciado (PID: $WORKER1_PID)"
sleep 3

# ─────────────────────────────────────────────────────────
step "3: Iniciando WORKER 2 (puerto 9092)"
# ─────────────────────────────────────────────────────────

sudo "${BIN_DIR}/worker" \
    --id worker2 \
    --port 9092 \
    --master http://localhost:8080 \
    > /tmp/worker2.log 2>&1 &
WORKER2_PID=$!
log "Worker 2 iniciado (PID: $WORKER2_PID)"
sleep 3

# ─────────────────────────────────────────────────────────
step "4: Estado del cluster"
# ─────────────────────────────────────────────────────────

info "Nodos registrados:"
curl -sf http://localhost:8080/api/nodes | jq '.nodes[] | {id, status, available_memory_MB: (.available_memory/1024/1024 | floor)}'

# ─────────────────────────────────────────────────────────
step "5: Programar 4 réplicas de un contenedor (Fase 3)"
# ─────────────────────────────────────────────────────────

info "Enviando solicitud de 4 réplicas al master..."
SCHEDULE_RESP=$(curl -sf -X POST http://localhost:8080/api/schedule \
    -H "Content-Type: application/json" \
    -d '{
        "image": "/tmp/rootfs",
        "command": ["/bin/sh", "-c", "echo Contenedor PID: $$ && sleep 60"],
        "replicas": 4,
        "memory": 67108864
    }')

echo "$SCHEDULE_RESP" | jq .
SCHEDULED=$(echo "$SCHEDULE_RESP" | jq -r '.scheduled')
log "${SCHEDULED} contenedores programados ✓"
sleep 2

info "Distribución de contenedores:"
curl -sf http://localhost:8080/api/containers | jq '.containers[] | {id: .id[:20], node_id, status}'

# ─────────────────────────────────────────────────────────
step "6: Simular fallo del Worker 1 (Fase 4 — Tolerancia a Fallos)"
# ─────────────────────────────────────────────────────────

warn "Matando Worker 1 para simular fallo de nodo..."
kill "$WORKER1_PID" 2>/dev/null || true
WORKER1_PID=""

info "Esperando que el Watchdog detecte el fallo (~20 segundos)..."
for i in $(seq 20 -1 1); do
    printf "\r  ${YELLOW}Esperando: ${i}s${NC}    "
    sleep 1
done
echo ""

info "Estado del cluster tras el fallo:"
curl -sf http://localhost:8080/api/nodes | jq '.nodes[] | {id, status}'

info "Contenedores (deben haberse reprogramado en Worker 2):"
curl -sf http://localhost:8080/api/containers | jq '.containers[] | {id: .id[:20], node_id, status}'

# ─────────────────────────────────────────────────────────
step "7: Resumen final"
# ─────────────────────────────────────────────────────────

TOTAL_CONTAINERS=$(curl -sf http://localhost:8080/api/containers | jq '.total')
HEALTHY_NODES=$(curl -sf http://localhost:8080/api/nodes | jq '[.nodes[] | select(.status == "healthy")] | length')

echo ""
echo -e "${GREEN}══════════════════════════════════════${NC}"
echo -e "${GREEN}  Demo completado exitosamente!${NC}"
echo -e "${GREEN}══════════════════════════════════════${NC}"
echo ""
echo -e "  Nodos activos (healthy): ${GREEN}${HEALTHY_NODES}${NC}"
echo -e "  Contenedores en cluster: ${GREEN}${TOTAL_CONTAINERS}${NC}"
echo ""
echo "Logs disponibles en:"
echo "  /tmp/master.log"
echo "  /tmp/worker1.log"
echo "  /tmp/worker2.log"
echo ""
info "Presiona Ctrl+C para terminar todos los procesos"

# Esperar indefinidamente
wait
