package raft

// raft.go — Algoritmo de Consenso Raft
//
// Raft es un algoritmo de consenso diseñado para ser más comprensible que
// Paxos. Garantiza que un grupo de servidores acuerden sobre una secuencia
// de valores (el "log") incluso si algunos servidores fallan.
//
// PROBLEMA QUE RESUELVE:
//   Tienes 3 nodos maestros. El cliente le dice al nodo 1: "ejecuta el
//   contenedor X en el worker 3". Si el nodo 1 muere antes de que los
//   otros 2 nodos se enteren, ¿se perdió la orden? Con Raft, NO.
//
// CONCEPTO CLAVE — El Log Replicado:
//   Todos los nodos tienen exactamente el mismo log de operaciones.
//   Una operación es "committed" cuando la mayoría de nodos la tienen.
//   Si el líder muere, el nuevo líder tendrá todas las operaciones committadas.
//
// ROLES:
//   Follower  → Estado inicial. Espera mensajes del líder.
//   Candidate → Intenta convertirse en líder cuando el líder tarda.
//   Leader    → Acepta operaciones de clientes y las replica a followers.
//
// ELECCIÓN DE LÍDER:
//   1. Si un follower no recibe heartbeats en [150ms-300ms], se convierte
//      en Candidate y empieza una elección.
//   2. El Candidate incrementa su "term" (número de mandato), se vota a
//      sí mismo, y pide votos a los demás nodos.
//   3. Si obtiene votos de la mayoría (N/2 + 1), se convierte en Leader.
//   4. El Leader envía heartbeats cada 50ms para evitar nuevas elecciones.
//
// REPLICACIÓN DE LOG:
//   1. El cliente envía una operación al Leader.
//   2. El Leader la añade a su log local.
//   3. El Leader replica la entrada a todos los Followers con AppendEntries.
//   4. Cuando la mayoría confirman, el Leader la marca como "committed".
//   5. El Leader aplica la operación a su máquina de estado y responde al cliente.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"sync"
	"time"
)

// State representa el rol actual del nodo Raft.
type State int

const (
	Follower  State = iota // esperando mensajes del líder
	Candidate              // intentando ser elegido líder
	Leader                 // dirige el cluster
)

func (s State) String() string {
	switch s {
	case Follower:
		return "Follower"
	case Candidate:
		return "Candidate"
	case Leader:
		return "Leader"
	default:
		return "Unknown"
	}
}

// LogEntry es una entrada en el log de Raft.
// Cada entrada representa una operación que ha sido (o será) aplicada
// a la máquina de estado del cluster.
type LogEntry struct {
	Term    int64       `json:"term"`    // mandato del líder que creó esta entrada
	Index   int64       `json:"index"`   // posición en el log (empieza en 1)
	Command interface{} `json:"command"` // la operación a aplicar
}

// ApplyMsg es el mensaje que Raft envía a la capa de aplicación
// cuando una entrada ha sido committada y está lista para aplicar.
type ApplyMsg struct {
	Index   int64
	Command interface{}
}

// Node es un nodo en el cluster Raft.
type Node struct {
	mu sync.Mutex

	// Identidad
	id    string   // identificador único (ej. "master1")
	peers []string // direcciones HTTP de los otros nodos (ej. ["localhost:8081"])

	// Estado persistente (en producción, sobreviviría reinicios gracias a un WAL)
	currentTerm int64  // último término que este servidor ha visto
	votedFor    string // candidato al que votamos en el término actual ("" = nadie)
	log         []LogEntry

	// Estado volátil (se recalcula al reiniciar)
	state       State
	commitIndex int64 // índice de la entrada más alta que ha sido committada
	lastApplied int64 // índice de la entrada más alta aplicada a la máquina de estado

	// Estado volátil del líder (solo válido cuando state == Leader)
	nextIndex  map[string]int64 // para cada peer, índice de la siguiente entrada a enviar
	matchIndex map[string]int64 // para cada peer, índice más alto conocido como replicado

	// Sincronización
	electionTimer *time.Timer

	// Canal donde enviamos las entradas committadas a la capa de aplicación
	ApplyCh chan ApplyMsg
}

const (
	electionTimeoutMin = 150 * time.Millisecond
	electionTimeoutMax = 300 * time.Millisecond
	heartbeatInterval  = 50 * time.Millisecond
)

// NewNode crea un nuevo nodo Raft.
func NewNode(id string, peers []string) *Node {
	n := &Node{
		id:          id,
		peers:       peers,
		state:       Follower,
		currentTerm: 0,
		votedFor:    "",
		// El log empieza con una entrada dummy en índice 0.
		// Simplifica los cálculos de "prevLogIndex" en AppendEntries.
		log:         []LogEntry{{Term: 0, Index: 0}},
		commitIndex: 0,
		lastApplied: 0,
		ApplyCh:     make(chan ApplyMsg, 256),
	}

	n.resetElectionTimer()
	return n
}

// IsLeader indica si este nodo es actualmente el líder.
func (n *Node) IsLeader() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state == Leader
}

// GetState devuelve el estado y término actual (útil para diagnóstico).
func (n *Node) GetState() (State, int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state, n.currentTerm
}

// Submit envía una operación al cluster.
// Solo tiene éxito si este nodo es el líder.
// La operación se committará cuando la mayoría de nodos la repliquen.
// Returns: índice en el log, término actual, si somos el líder.
func (n *Node) Submit(command interface{}) (int64, int64, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.state != Leader {
		return 0, n.currentTerm, false
	}

	idx := int64(len(n.log))
	entry := LogEntry{
		Term:    n.currentTerm,
		Index:   idx,
		Command: command,
	}
	n.log = append(n.log, entry)

	log.Printf("[Raft %s] Nueva entrada en log: índice=%d, término=%d", n.id, idx, n.currentTerm)

	return idx, n.currentTerm, true
}

// --- ELECCIÓN DE LÍDER ---

func randomElectionTimeout() time.Duration {
	extra := time.Duration(rand.Int63n(int64(electionTimeoutMax - electionTimeoutMin)))
	return electionTimeoutMin + extra
}

func (n *Node) resetElectionTimer() {
	if n.electionTimer != nil {
		n.electionTimer.Stop()
	}
	n.electionTimer = time.AfterFunc(randomElectionTimeout(), n.startElection)
}

func (n *Node) startElection() {
	n.mu.Lock()

	if n.state == Leader {
		n.mu.Unlock()
		return
	}

	// Transición a Candidate
	n.state = Candidate
	n.currentTerm++
	n.votedFor = n.id
	term := n.currentTerm
	lastIdx := int64(len(n.log) - 1)
	lastTerm := n.log[lastIdx].Term

	n.mu.Unlock()

	log.Printf("[Raft %s] Iniciando elección para el término %d", n.id, term)

	votes := 1 // voto propio
	needed := (len(n.peers)/2 + 1) // mayoría sin contar a nosotros mismos
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, peer := range n.peers {
		wg.Add(1)
		go func(peer string) {
			defer wg.Done()

			resp, err := sendRequestVote(peer, VoteRequest{
				Term:         term,
				CandidateID:  n.id,
				LastLogIndex: lastIdx,
				LastLogTerm:  lastTerm,
			})
			if err != nil {
				return
			}

			n.mu.Lock()
			defer n.mu.Unlock()

			// Si vemos un término mayor, volvemos a Follower
			if resp.Term > n.currentTerm {
				n.stepDown(resp.Term)
				return
			}

			if resp.VoteGranted && n.state == Candidate && n.currentTerm == term {
				mu.Lock()
				votes++
				v := votes
				mu.Unlock()

				if v >= needed && n.state == Candidate {
					n.becomeLeader()
				}
			}
		}(peer)
	}

	wg.Wait()

	n.mu.Lock()
	if n.state == Candidate {
		// Verificar si ya tenemos mayoría (caso: 0 peers = single-node cluster)
		mu.Lock()
		v := votes
		mu.Unlock()
		if v >= needed {
			n.becomeLeader()
		} else {
			// No ganamos: reiniciar el timer para intentar de nuevo
			n.resetElectionTimer()
		}
	}
	n.mu.Unlock()
}

// becomeLeader debe llamarse con n.mu BLOQUEADO.
func (n *Node) becomeLeader() {
	if n.state == Leader {
		return
	}

	log.Printf("[Raft %s] *** NUEVO LÍDER del término %d ***", n.id, n.currentTerm)
	n.state = Leader

	// Inicializar el estado del líder
	n.nextIndex = make(map[string]int64)
	n.matchIndex = make(map[string]int64)
	lastIdx := int64(len(n.log) - 1)
	for _, peer := range n.peers {
		n.nextIndex[peer] = lastIdx + 1
		n.matchIndex[peer] = 0
	}

	// Detener el election timer (el líder no necesita esperar heartbeats)
	if n.electionTimer != nil {
		n.electionTimer.Stop()
	}

	go n.sendHeartbeats()
}

// stepDown hace que el nodo abandone cualquier rol de líder/candidato.
// Debe llamarse con n.mu BLOQUEADO.
func (n *Node) stepDown(newTerm int64) {
	n.currentTerm = newTerm
	n.state = Follower
	n.votedFor = ""
	n.resetElectionTimer()
}

// --- REPLICACIÓN DE LOG ---

func (n *Node) sendHeartbeats() {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	for range ticker.C {
		n.mu.Lock()
		if n.state != Leader {
			n.mu.Unlock()
			return
		}
		term := n.currentTerm
		// Single-node: no hay peers pero igual hay que committar entradas
		if len(n.peers) == 0 {
			n.tryCommit()
			n.mu.Unlock()
			continue
		}
		n.mu.Unlock()

		for _, peer := range n.peers {
			go n.replicateLog(peer, term)
		}
	}
}

func (n *Node) replicateLog(peer string, term int64) {
	n.mu.Lock()

	if n.state != Leader || n.currentTerm != term {
		n.mu.Unlock()
		return
	}

	nextIdx := n.nextIndex[peer]
	prevIdx := nextIdx - 1
	prevTerm := n.log[prevIdx].Term

	// Copiar las entradas pendientes de enviar a este peer
	entries := make([]LogEntry, len(n.log[nextIdx:]))
	copy(entries, n.log[nextIdx:])

	req := AppendEntriesRequest{
		Term:         term,
		LeaderID:     n.id,
		PrevLogIndex: prevIdx,
		PrevLogTerm:  prevTerm,
		Entries:      entries,
		LeaderCommit: n.commitIndex,
	}

	n.mu.Unlock()

	resp, err := sendAppendEntries(peer, req)
	if err != nil {
		return // el peer no está disponible, reintentaremos en el próximo heartbeat
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	if resp.Term > n.currentTerm {
		n.stepDown(resp.Term)
		return
	}

	if n.state != Leader || n.currentTerm != term {
		return
	}

	if resp.Success {
		if len(entries) > 0 {
			n.matchIndex[peer] = entries[len(entries)-1].Index
			n.nextIndex[peer] = n.matchIndex[peer] + 1
		}
		n.tryCommit()
	} else {
		// Inconsistencia de log: retroceder y reintentar
		if n.nextIndex[peer] > 1 {
			n.nextIndex[peer]--
		}
	}
}

// tryCommit avanza el commitIndex si la mayoría de nodos han replicado
// la entrada. Debe llamarse con n.mu BLOQUEADO.
func (n *Node) tryCommit() {
	// Buscar el índice más alto que la mayoría tiene
	for idx := int64(len(n.log) - 1); idx > n.commitIndex; idx-- {
		// Solo se pueden committar entradas del término actual
		if n.log[idx].Term != n.currentTerm {
			continue
		}

		count := 1 // el propio líder
		for _, matchIdx := range n.matchIndex {
			if matchIdx >= idx {
				count++
			}
		}

		// ¿Tiene la mayoría?
		if count > (len(n.peers)+1)/2 {
			n.commitIndex = idx
			n.applyCommitted()
			break
		}
	}
}

// applyCommitted aplica las entradas committadas a la máquina de estado.
// Debe llamarse con n.mu BLOQUEADO.
func (n *Node) applyCommitted() {
	for n.lastApplied < n.commitIndex {
		n.lastApplied++
		if n.lastApplied < int64(len(n.log)) {
			entry := n.log[n.lastApplied]
			// Enviar a la capa de aplicación sin bloquear
			select {
			case n.ApplyCh <- ApplyMsg{Index: entry.Index, Command: entry.Command}:
			default:
				log.Printf("[Raft %s] Canal ApplyCh lleno, se descartó entrada %d", n.id, entry.Index)
			}
		}
	}
}

// --- RPC TYPES (compartidos con handlers HTTP) ---

// VoteRequest es enviado por un Candidate durante una elección.
type VoteRequest struct {
	Term         int64  `json:"term"`
	CandidateID  string `json:"candidate_id"`
	LastLogIndex int64  `json:"last_log_index"`
	LastLogTerm  int64  `json:"last_log_term"`
}

type VoteResponse struct {
	Term        int64 `json:"term"`
	VoteGranted bool  `json:"vote_granted"`
}

// AppendEntriesRequest es enviado por el Leader para replicar entradas
// y también como heartbeat (cuando Entries está vacío).
type AppendEntriesRequest struct {
	Term         int64      `json:"term"`
	LeaderID     string     `json:"leader_id"`
	PrevLogIndex int64      `json:"prev_log_index"`
	PrevLogTerm  int64      `json:"prev_log_term"`
	Entries      []LogEntry `json:"entries"`
	LeaderCommit int64      `json:"leader_commit"`
}

type AppendEntriesResponse struct {
	Term    int64 `json:"term"`
	Success bool  `json:"success"`
}

// --- HANDLERS HTTP (reciben RPCs de otros nodos) ---

// RegisterHandlers registra los handlers de Raft en el mux HTTP dado.
func (n *Node) RegisterHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/raft/request-vote", n.handleRequestVote)
	mux.HandleFunc("/raft/append-entries", n.handleAppendEntries)
}

func (n *Node) handleRequestVote(w http.ResponseWriter, r *http.Request) {
	var req VoteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	resp := VoteResponse{Term: n.currentTerm, VoteGranted: false}

	// Regla 1: si el término del candidato es menor que el nuestro, rechazar
	if req.Term < n.currentTerm {
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
		return
	}

	// Si vemos un término mayor, actualizamos y nos convertimos en Follower
	if req.Term > n.currentTerm {
		n.stepDown(req.Term)
	}

	// Regla 2: solo votar si no hemos votado en este término (o ya votamos por este candidato)
	// Y el log del candidato está al menos tan actualizado como el nuestro.
	lastIdx := int64(len(n.log) - 1)
	lastTerm := n.log[lastIdx].Term

	logOK := req.LastLogTerm > lastTerm ||
		(req.LastLogTerm == lastTerm && req.LastLogIndex >= lastIdx)

	if (n.votedFor == "" || n.votedFor == req.CandidateID) && logOK {
		n.votedFor = req.CandidateID
		resp.VoteGranted = true
		n.resetElectionTimer() // resetear: si alguien está siendo elegido, no necesitamos iniciar otra elección
		log.Printf("[Raft %s] Votando por %s en el término %d", n.id, req.CandidateID, req.Term)
	}

	resp.Term = n.currentTerm
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

func (n *Node) handleAppendEntries(w http.ResponseWriter, r *http.Request) {
	var req AppendEntriesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	resp := AppendEntriesResponse{Term: n.currentTerm, Success: false}

	// Rechazar mensajes de líderes con términos obsoletos
	if req.Term < n.currentTerm {
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
		return
	}

	// Hay un líder válido: resetear nuestro election timer
	n.resetElectionTimer()

	if req.Term > n.currentTerm {
		n.stepDown(req.Term)
	} else {
		n.state = Follower
	}

	// Verificar consistencia del log
	// ¿Tenemos la entrada prevLogIndex con el término correcto?
	if req.PrevLogIndex >= int64(len(n.log)) ||
		n.log[req.PrevLogIndex].Term != req.PrevLogTerm {
		resp.Term = n.currentTerm
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
		return
	}

	// Añadir las nuevas entradas al log
	for i, entry := range req.Entries {
		idx := req.PrevLogIndex + 1 + int64(i)
		if idx < int64(len(n.log)) {
			if n.log[idx].Term != entry.Term {
				// Conflicto: truncar el log desde aquí
				n.log = n.log[:idx]
			} else {
				continue // ya tenemos esta entrada
			}
		}
		n.log = append(n.log, entry)
	}

	// Actualizar commitIndex según el del líder
	if req.LeaderCommit > n.commitIndex {
		lastNewEntry := req.PrevLogIndex + int64(len(req.Entries))
		if req.LeaderCommit < lastNewEntry {
			n.commitIndex = req.LeaderCommit
		} else {
			n.commitIndex = lastNewEntry
		}
		n.applyCommitted()
	}

	resp.Success = true
	resp.Term = n.currentTerm
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

// --- CLIENTE HTTP (envía RPCs a otros nodos) ---

var raftClient = &http.Client{Timeout: 100 * time.Millisecond}

func sendRequestVote(peer string, req VoteRequest) (*VoteResponse, error) {
	body, _ := json.Marshal(req)
	httpResp, err := raftClient.Post(
		fmt.Sprintf("http://%s/raft/request-vote", peer),
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	var resp VoteResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func sendAppendEntries(peer string, req AppendEntriesRequest) (*AppendEntriesResponse, error) {
	body, _ := json.Marshal(req)
	httpResp, err := raftClient.Post(
		fmt.Sprintf("http://%s/raft/append-entries", peer),
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	var resp AppendEntriesResponse
	if err := json.NewDecoder(httpResp.Body).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
