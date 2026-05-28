# Orquestador — Container Orchestrator from Scratch

Un orquestador de contenedores construido desde cero en Go, implementando las
mismas primitivas que usa Kubernetes internamente: namespaces Linux, cgroups,
redes virtuales, consenso distribuido Raft y tolerancia a fallos.

---

## Arquitectura

```
┌──────────────────────────────────────────────────────┐
│                    MASTER NODE                       │
│  ┌──────────┐  ┌───────────┐  ┌──────────────────┐  │
│  │ API HTTP │  │ Scheduler │  │  Raft Consensus  │  │
│  │ /api/... │  │ (memoria) │  │  (estado dist.)  │  │
│  └──────────┘  └───────────┘  └──────────────────┘  │
│  ┌─────────────────────────────────────────────────┐ │
│  │           Watchdog (detección de fallos)        │ │
│  └─────────────────────────────────────────────────┘ │
└───────────────────────┬──────────────────────────────┘
                        │ HTTP JSON
          ┌─────────────┴──────────────┐
          │                            │
┌─────────▼──────────┐    ┌────────────▼────────────┐
│    WORKER NODE 1   │    │    WORKER NODE 2        │
│  ┌──────────────┐  │    │  ┌──────────────────┐   │
│  │  Container   │  │    │  │    Container     │   │
│  │  Runtime     │  │    │  │    Runtime       │   │
│  │  (ns+cgroup) │  │    │  │    (ns+cgroup)   │   │
│  └──────────────┘  │    │  └──────────────────┘   │
│  ┌──────────────┐  │    │  ┌──────────────────┐   │
│  │  Heartbeat   │  │    │  │    Heartbeat     │   │
│  └──────────────┘  │    │  └──────────────────┘   │
└────────────────────┘    └─────────────────────────┘
```

## Fases implementadas

| Fase | Concepto | Archivos clave |
|------|----------|----------------|
| 1 | Namespaces Linux + cgroups v2 | `internal/container/` |
| 2 | Bridge + veth pairs + NAT | `internal/network/` |
| 3 | Raft consensus + Scheduler gRPC-style | `internal/raft/`, `internal/cluster/` |
| 4 | Heartbeats + FSM + Watchdog | `internal/health/` |

---

## Prerequisitos: Configurar WSL2 en Windows

> WSL2 es un kernel Linux real corriendo dentro de Windows. Es gratis y viene
> incluido en Windows 10 (versión 2004+) y Windows 11.

### 1. Instalar WSL2

Abre **PowerShell como Administrador** y ejecuta:

```powershell
wsl --install
# Reinicia cuando se te pida
```

Cuando reinicies, se abrirá Ubuntu automáticamente. Crea tu usuario y contraseña.

### 2. Instalar Go dentro de WSL2

Abre la terminal de Ubuntu (WSL2) y ejecuta:

```bash
# Descargar Go 1.22
wget https://go.dev/dl/go1.22.0.linux-amd64.tar.gz
sudo tar -C /usr/local -xzf go1.22.0.linux-amd64.tar.gz

# Agregar al PATH
echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.bashrc
source ~/.bashrc

# Verificar
go version   # debe mostrar: go version go1.22.0 linux/amd64
```

### 3. Instalar dependencias del sistema

```bash
sudo apt-get update
sudo apt-get install -y build-essential iproute2 iptables wget
```

### 4. Preparar un rootfs mínimo (Alpine Linux)

Los contenedores necesitan un sistema de archivos raíz. Usaremos Alpine Linux
porque pesa solo ~3 MB:

```bash
mkdir -p /tmp/rootfs
wget -O /tmp/alpine.tar.gz \
  https://dl-cdn.alpinelinux.org/alpine/v3.19/releases/x86_64/alpine-minirootfs-3.19.0-x86_64.tar.gz
sudo tar -xzf /tmp/alpine.tar.gz -C /tmp/rootfs
```

### 5. Compilar y ejecutar

Accede a tu proyecto desde WSL2. Si el proyecto está en
`C:\Users\jomi2\OneDrive\Documents\Orquestador`, dentro de WSL2 la ruta es:

```bash
cd /mnt/c/Users/jomi2/OneDrive/Documents/Orquestador
make deps
make build
```

---

## Uso rápido

### Fase 1 — Ejecutar un contenedor aislado

```bash
# Crear un contenedor con límite de 64 MB de RAM y 50% CPU
sudo ./bin/orq run \
  --rootfs   /tmp/rootfs \
  --hostname mi-contenedor \
  --memory   67108864 \
  --cpu      50000 \
  -- /bin/sh -c "echo 'Soy PID 1 en mi universo' && cat /proc/self/status"
```

### Fase 2 — Red virtual entre contenedores

```bash
# El runtime crea automáticamente la red cuando se inicia el master
sudo ./bin/master --id master1 --port 8080
```

### Fase 3 — Clúster de 3 nodos (en terminales separadas)

```bash
# Terminal 1: Master
sudo ./bin/master --id master1 --port 8080 \
  --peers "localhost:8081,localhost:8082"

# Terminal 2: Worker 1
sudo ./bin/worker --id worker1 --port 9091 --master http://localhost:8080

# Terminal 3: Worker 2
sudo ./bin/worker --id worker2 --port 9092 --master http://localhost:8080

# Terminal 4: Programar 3 réplicas de un contenedor
curl -X POST http://localhost:8080/api/schedule \
  -H "Content-Type: application/json" \
  -d '{"image":"/tmp/rootfs","command":["/bin/sh","-c","sleep 60"],
       "replicas":3,"memory":33554432}'
```

### Fase 4 — Tolerancia a fallos

```bash
# Ver estado del cluster
make status

# Simular fallo: mata el worker1 (Ctrl+C en su terminal)
# El master detecta la ausencia de heartbeats en ~15s y
# reprograma los contenedores en el worker2 automáticamente
make status   # los contenedores habrán migrado
```

---

## Estructura del proyecto

```
cmd/
  runtime/main.go     CLI del runtime de contenedores (Fase 1)
  master/main.go      Nodo maestro (Fases 3+4)
  worker/main.go      Nodo trabajador (Fases 3+4)
internal/
  container/          Namespaces + cgroups + rootfs  (Fase 1)
  network/            Bridge + veth + NAT            (Fase 2)
  raft/               Algoritmo de consenso Raft     (Fase 3)
  cluster/            Scheduler + estado del cluster (Fase 3)
  health/             Heartbeat + FSM + Watchdog     (Fase 4)
  api/                HTTP API y tipos compartidos
scripts/
  setup-wsl2.sh       Script de instalación completo
  demo.sh             Demo automático multi-nodo
```
