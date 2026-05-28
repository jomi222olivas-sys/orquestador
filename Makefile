GOBIN ?= $(shell go env GOPATH)/bin
GOOS   = linux
GOARCH = amd64

# Build all binaries (must run on / for Linux)
.PHONY: all build clean test run-master run-worker demo

all: build

build:
	GOOS=$(GOOS) GOARCH=$(GOARCH) go build -o bin/orq        ./cmd/runtime
	GOOS=$(GOOS) GOARCH=$(GOARCH) go build -o bin/master     ./cmd/master
	GOOS=$(GOOS) GOARCH=$(GOARCH) go build -o bin/worker     ./cmd/worker

# Download modules
deps:
	go mod tidy
	go mod download

# Run tests
test:
	go test ./...

# --- Demo targets (run inside WSL2 / Linux) ---

# Start a 1-master + 2-worker cluster locally for demo purposes
run-master:
	sudo ./bin/master \
		--id     master1 \
		--port   8080 \
		--peers  "" 

run-worker1:
	sudo ./bin/worker \
		--id     worker1 \
		--port   9091 \
		--master http://localhost:8080

run-worker2:
	sudo ./bin/worker \
		--id     worker2 \
		--port   9092 \
		--master http://localhost:8080

# Example: schedule a container
schedule:
	curl -s -X POST http://localhost:8080/api/schedule \
		-H "Content-Type: application/json" \
		-d '{"image":"/tmp/rootfs","command":["/bin/sh","-c","echo hola && sleep 30"],"replicas":2,"memory":67108864}' | jq .

# List cluster state
status:
	@echo "=== Nodes ===" && curl -s http://localhost:8080/api/nodes | jq .
	@echo "=== Containers ===" && curl -s http://localhost:8080/api/containers | jq .

clean:
	rm -rf bin/
