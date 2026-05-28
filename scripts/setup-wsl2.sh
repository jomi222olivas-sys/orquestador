#!/bin/bash
# scripts/setup-wsl2.sh
#
# Script de instalación completo para el Orquestador en WSL2 (Ubuntu).
# Ejecutar dentro de la terminal de Ubuntu en WSL2.
#
# Uso:
#   chmod +x scripts/setup-wsl2.sh
#   sudo ./scripts/setup-wsl2.sh

set -e  # salir si cualquier comando falla

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # sin color

log()     { echo -e "${GREEN}[+]${NC} $1"; }
warn()    { echo -e "${YELLOW}[!]${NC} $1"; }
error()   { echo -e "${RED}[✗]${NC} $1"; exit 1; }
section() { echo -e "\n${BLUE}══════════════════════════════════════${NC}"; echo -e "${BLUE}  $1${NC}"; echo -e "${BLUE}══════════════════════════════════════${NC}\n"; }

# Verificar que estamos en Linux
if [[ "$(uname -s)" != "Linux" ]]; then
    error "Este script debe ejecutarse dentro de WSL2 (Ubuntu Linux), no en Windows"
fi

section "1. Herramientas del sistema"

log "Actualizando lista de paquetes..."
apt-get update -qq

log "Instalando herramientas de red y build..."
apt-get install -y -qq \
    build-essential \
    iproute2 \
    iptables \
    net-tools \
    wget \
    curl \
    jq \
    git

# Verificar soporte de cgroups v2
if [[ -d "/sys/fs/cgroup/cgroup.controllers" ]]; then
    log "cgroups v2 detectado ✓"
else
    warn "cgroups v2 no detectado. Puede que necesites configurar WSL2."
    warn "Añade a C:\\Users\\<tuUsuario>\\.wslconfig:"
    warn "  [wsl2]"
    warn "  kernelCommandLine = cgroup_no_v1=all systemd.unified_cgroup_hierarchy=1"
fi

# Verificar soporte de overlay filesystem
if modprobe overlay 2>/dev/null; then
    log "overlay filesystem disponible ✓"
else
    warn "overlay filesystem no disponible (necesario para Fase 2 avanzada)"
fi

section "2. Instalar Go 1.22"

GO_VERSION="1.22.0"
GO_ARCHIVE="go${GO_VERSION}.linux-amd64.tar.gz"
GO_URL="https://go.dev/dl/${GO_ARCHIVE}"
GO_INSTALL_DIR="/usr/local"

if command -v go &>/dev/null && go version | grep -q "go1.22"; then
    log "Go $(go version | awk '{print $3}') ya instalado ✓"
else
    log "Descargando Go ${GO_VERSION}..."
    wget -q --show-progress -O "/tmp/${GO_ARCHIVE}" "${GO_URL}"

    log "Instalando Go en ${GO_INSTALL_DIR}..."
    rm -rf "${GO_INSTALL_DIR}/go"
    tar -C "${GO_INSTALL_DIR}" -xzf "/tmp/${GO_ARCHIVE}"
    rm "/tmp/${GO_ARCHIVE}"

    # Añadir al PATH
    GO_PATH_LINE='export PATH=$PATH:/usr/local/go/bin'
    for rc in /etc/profile ~/.bashrc ~/.zshrc; do
        if [[ -f "$rc" ]] && ! grep -q "/usr/local/go/bin" "$rc"; then
            echo "$GO_PATH_LINE" >> "$rc"
        fi
    done

    export PATH=$PATH:/usr/local/go/bin
    log "Go instalado: $(go version) ✓"
fi

section "3. Preparar rootfs Alpine Linux (para contenedores)"

ROOTFS_DIR="/tmp/rootfs"
ALPINE_VERSION="3.19"
ALPINE_URL="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VERSION}/releases/x86_64/alpine-minirootfs-${ALPINE_VERSION}.0-x86_64.tar.gz"
ALPINE_ARCHIVE="/tmp/alpine-rootfs.tar.gz"

if [[ -f "${ROOTFS_DIR}/bin/sh" ]]; then
    log "Rootfs Alpine ya existe en ${ROOTFS_DIR} ✓"
else
    log "Descargando Alpine Linux ${ALPINE_VERSION} (~3 MB)..."
    mkdir -p "${ROOTFS_DIR}"
    wget -q --show-progress -O "${ALPINE_ARCHIVE}" "${ALPINE_URL}"

    log "Extrayendo rootfs..."
    tar -xzf "${ALPINE_ARCHIVE}" -C "${ROOTFS_DIR}"
    rm "${ALPINE_ARCHIVE}"

    log "Rootfs Alpine preparado en ${ROOTFS_DIR} ✓"
fi

# Verificar que el rootfs tiene un shell
if [[ -f "${ROOTFS_DIR}/bin/sh" ]]; then
    log "Shell disponible en rootfs: ${ROOTFS_DIR}/bin/sh ✓"
else
    error "No se encontró shell en el rootfs"
fi

section "4. Compilar el Orquestador"

# Encontrar el directorio del proyecto
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(dirname "${SCRIPT_DIR}")"

cd "${PROJECT_DIR}"
log "Directorio del proyecto: ${PROJECT_DIR}"

log "Descargando dependencias de Go..."
/usr/local/go/bin/go mod tidy

log "Compilando binarios..."
/usr/local/go/bin/go build -o bin/orq    ./cmd/runtime
/usr/local/go/bin/go build -o bin/master ./cmd/master
/usr/local/go/bin/go build -o bin/worker ./cmd/worker

log "Binarios compilados:"
ls -lh bin/

section "5. Verificación final"

# Verificar que podemos crear namespaces
if unshare --pid --fork --mount-proc echo "ok" &>/dev/null; then
    log "Creación de namespaces PID: ✓"
else
    warn "No se pueden crear namespaces PID (puede necesitar 'sudo')"
fi

# Verificar iptables
if iptables -L -n &>/dev/null; then
    log "iptables disponible ✓"
else
    warn "iptables no disponible o sin permisos"
fi

echo ""
echo -e "${GREEN}╔════════════════════════════════════════════╗${NC}"
echo -e "${GREEN}║  ¡Instalación completada exitosamente! 🎉  ║${NC}"
echo -e "${GREEN}╚════════════════════════════════════════════╝${NC}"
echo ""
echo "Para probar el sistema:"
echo ""
echo "  # Fase 1 — Ejecutar un contenedor aislado:"
echo "  sudo ./bin/orq run --rootfs /tmp/rootfs -- /bin/sh"
echo ""
echo "  # Fase 3+4 — Cluster completo:"
echo "  sudo ./scripts/demo.sh"
echo ""
