package protocol

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/transport"
)

// FaultBehavior allows tests to simulate Byzantine node faults cleanly.
type FaultBehavior string

const (
	FaultNone         FaultBehavior = "none"
	FaultSilent       FaultBehavior = "silent"        // Drops all consensus & reply traffic
	FaultCorruptReply FaultBehavior = "corrupt_reply" // Sends tampered reply digest
	FaultEquivocate   FaultBehavior = "equivocate"    // Primary sends conflicting digests
)

// NodeStatus reports runtime state and metrics for healthchecks and instrumentation.
type NodeStatus struct {
	ReplicaID          int                    `json:"replica_id"`
	Name               string                 `json:"name"`
	N                  int                    `json:"n"`
	F                  int                    `json:"f"`
	View               uint64                 `json:"view"`
	IsPrimary          bool                   `json:"is_primary"`
	NextSeq            uint64                 `json:"next_seq"`
	LastExecSeq        uint64                 `json:"last_exec_seq"`
	LastPersistedSeq   uint64                 `json:"last_persisted_seq"`
	LowWatermark       uint64                 `json:"low_watermark"`
	InViewChange       bool                   `json:"in_view_change"`
	PendingRequests    int                    `json:"pending_requests"`
	LogEntries         int                    `json:"log_entries"`
	PrePreparedEntries int                    `json:"preprepared_entries"`
	PreparedEntries    int                    `json:"prepared_entries"`
	CommittedEntries   int                    `json:"committed_entries"`
	ExecutedEntries    int                    `json:"executed_entries"`
	MaxPrepareMessages int                    `json:"max_prepare_messages"`
	MaxCommitMessages  int                    `json:"max_commit_messages"`
	ProgressSeq        uint64                 `json:"progress_seq"`
	ProgressPrepared   bool                   `json:"progress_prepared"`
	ProgressCommitted  bool                   `json:"progress_committed"`
	ProgressExecuted   bool                   `json:"progress_executed"`
	PrepareReplicaIDs  []int                  `json:"prepare_replica_ids"`
	CommitReplicaIDs   []int                  `json:"commit_replica_ids"`
	PeerLinksConnected int                    `json:"peer_links_connected"`
	PeerLinksTotal     int                    `json:"peer_links_total"`
	Network            transport.NetworkStats `json:"network"`
	Storage            app.StorageStats       `json:"storage"`
}

type logEntry struct {
	view                    uint64
	seq                     uint64
	digest                  string
	prePrepare              *PrePrepare
	lastPrePrepareBroadcast time.Time
	lastVoteBroadcast       time.Time
	prepares                map[int]Prepare
	commits                 map[int]Commit
	prepared                bool
	committed               bool
	executed                bool
}

type seqKey struct {
	view uint64
	seq  uint64
}

// Node implements a single-layer classical PBFT replica.
type Node struct {
	id       int
	cfg      *config.ClusterConfig
	keyPair  *crypto.KeyPair
	peerPubs map[int]ed25519.PublicKey
	sm       *app.StateMachine

	p2pServer    *transport.Server
	clientServer *transport.Server
	peerMesh     *transport.PeerMesh
	netMetrics   *transport.Metrics

	mu            sync.Mutex
	view          uint64
	nextSeq       uint64
	lastExecSeq   uint64
	lowWatermark  uint64
	highWatermark uint64
	inViewChange  bool

	logs        map[seqKey]*logEntry
	seqByReq    map[string]uint64 // clientID|reqID -> assigned seq
	dedup       map[string]Reply  // clientID|reqID -> cached Reply
	checkpoints map[uint64]map[int]Checkpoint
	stableCps   map[uint64][]Checkpoint
	viewChanges map[uint64]map[int]ViewChange
	pendingReqs map[string]time.Time // clientID|reqID -> first seen time (for backup view-change timer)

	clientConns map[string]*transport.Conn // muxID -> active client connection
	connMuxIDs  map[*transport.Conn]string

	execCh   chan uint64
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	faultMode atomic.Value // FaultBehavior
}

// NewNode creates a PBFT replica bound to P2P and client listen addresses.
func NewNode(id int, cfg *config.ClusterConfig, sm *app.StateMachine, p2pListenAddr, clientListenAddr string) (*Node, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if _, ok := cfg.ReplicaByID(id); !ok {
		return nil, fmt.Errorf("replica id %d not in cluster config", id)
	}

	peerPubs := make(map[int]ed25519.PublicKey, cfg.N)
	var selfKey *crypto.KeyPair
	for _, r := range cfg.Replicas {
		kp := crypto.DeriveReplicaKeyPair(cfg.ClusterName, r.ID)
		if r.PublicKey != "" {
			pub, err := crypto.DecodePublicKey(r.PublicKey)
			if err != nil {
				return nil, fmt.Errorf("decode public key for replica %d: %w", r.ID, err)
			}
			peerPubs[r.ID] = pub
		} else {
			peerPubs[r.ID] = kp.PublicKey
		}
		if r.ID == id {
			selfKey = kp
		}
	}

	lastExec, err := sm.Store().LastExecSeq()
	if err != nil {
		return nil, fmt.Errorf("read last_exec_seq: %w", err)
	}

	wmWindow := cfg.WatermarkWindow
	if wmWindow < 1000 {
		wmWindow = 1000
	}

	n := &Node{
		id:            id,
		cfg:           cfg,
		keyPair:       selfKey,
		peerPubs:      peerPubs,
		sm:            sm,
		netMetrics:    &transport.Metrics{},
		nextSeq:       lastExec + 1,
		lastExecSeq:   lastExec,
		lowWatermark:  lastExec,
		highWatermark: lastExec + wmWindow,
		logs:          make(map[seqKey]*logEntry),
		seqByReq:      make(map[string]uint64),
		dedup:         make(map[string]Reply),
		checkpoints:   make(map[uint64]map[int]Checkpoint),
		stableCps:     make(map[uint64][]Checkpoint),
		viewChanges:   make(map[uint64]map[int]ViewChange),
		pendingReqs:   make(map[string]time.Time),
		clientConns:   make(map[string]*transport.Conn),
		connMuxIDs:    make(map[*transport.Conn]string),
		execCh:        make(chan uint64, 4096),
		stopCh:        make(chan struct{}),
	}
	n.faultMode.Store(FaultNone)

	p2pSrv, err := transport.NewServer(p2pListenAddr, n.netMetrics, n.onP2PMessage, nil)
	if err != nil {
		return nil, fmt.Errorf("start p2p server: %w", err)
	}
	n.p2pServer = p2pSrv

	clientSrv, err := transport.NewServer(clientListenAddr, n.netMetrics, n.onClientMessage, n.onClientDisconnect)
	if err != nil {
		p2pSrv.Stop()
		return nil, fmt.Errorf("start client server: %w", err)
	}
	n.clientServer = clientSrv

	peerAddrs := make(map[int]string, cfg.N)
	for _, r := range cfg.Replicas {
		peerAddrs[r.ID] = r.P2PAddr()
	}
	n.peerMesh = transport.NewPeerMesh(id, peerAddrs, n.netMetrics)

	return n, nil
}

// Start launches the TCP servers, ordered executor loop, view-change watchdog,
// and consensus-message retransmission loop.
func (n *Node) Start() {
	n.wg.Add(5)
	go func() {
		defer n.wg.Done()
		n.p2pServer.Serve()
	}()
	go func() {
		defer n.wg.Done()
		n.clientServer.Serve()
	}()
	go func() {
		defer n.wg.Done()
		n.execLoop()
	}()
	go func() {
		defer n.wg.Done()
		n.watchdogLoop()
	}()
	go func() {
		defer n.wg.Done()
		n.retryLoop()
	}()
}

// Stop gracefully shuts down networking, executor, and background loops.
func (n *Node) Stop() {
	n.stopOnce.Do(func() {
		close(n.stopCh)
		n.p2pServer.Stop()
		n.clientServer.Stop()
		n.peerMesh.Close()
	})
	n.wg.Wait()
}

// P2PAddr returns the actual bound P2P listener address.
func (n *Node) P2PAddr() string {
	return n.p2pServer.Addr()
}

// ClientAddr returns the actual bound client listener address.
func (n *Node) ClientAddr() string {
	return n.clientServer.Addr()
}

// SetFaultMode configures Byzantine fault behavior (for automated BFT testing).
func (n *Node) SetFaultMode(mode FaultBehavior) {
	n.faultMode.Store(mode)
}

func (n *Node) isSilent() bool {
	return n.faultMode.Load().(FaultBehavior) == FaultSilent
}

// Status returns a snapshot of consensus, network, and storage state.
func (n *Node) Status() NodeStatus {
	n.mu.Lock()
	view := n.view
	nextSeq := n.nextSeq
	lastExec := n.lastExecSeq
	lowWm := n.lowWatermark
	inVC := n.inViewChange
	status := NodeStatus{
		ReplicaID:         n.id,
		N:                 n.cfg.N,
		F:                 n.cfg.F,
		View:              view,
		IsPrimary:         n.cfg.PrimaryForView(view) == n.id,
		NextSeq:           nextSeq,
		LastExecSeq:       lastExec,
		LowWatermark:      lowWm,
		InViewChange:      inVC,
		PendingRequests:   len(n.pendingReqs),
		LogEntries:        len(n.logs),
		PrepareReplicaIDs: make([]int, 0),
		CommitReplicaIDs:  make([]int, 0),
	}
	var progressView uint64
	for key, entry := range n.logs {
		if entry.prePrepare != nil {
			status.PrePreparedEntries++
		}
		if entry.prepared {
			status.PreparedEntries++
		}
		if entry.committed {
			status.CommittedEntries++
		}
		if entry.executed {
			status.ExecutedEntries++
		}
		if prepareCount := len(entry.prepares); prepareCount > status.MaxPrepareMessages {
			status.MaxPrepareMessages = prepareCount
		}
		if commitCount := len(entry.commits); commitCount > status.MaxCommitMessages {
			status.MaxCommitMessages = commitCount
		}
		if key.seq > status.ProgressSeq || (key.seq == status.ProgressSeq && key.view > progressView) {
			status.ProgressSeq = key.seq
			progressView = key.view
			status.ProgressPrepared = entry.prepared
			status.ProgressCommitted = entry.committed
			status.ProgressExecuted = entry.executed
			status.PrepareReplicaIDs = status.PrepareReplicaIDs[:0]
			status.CommitReplicaIDs = status.CommitReplicaIDs[:0]
			for replicaID := range entry.prepares {
				status.PrepareReplicaIDs = append(status.PrepareReplicaIDs, replicaID)
			}
			for replicaID := range entry.commits {
				status.CommitReplicaIDs = append(status.CommitReplicaIDs, replicaID)
			}
		}
	}
	sort.Ints(status.PrepareReplicaIDs)
	sort.Ints(status.CommitReplicaIDs)
	n.mu.Unlock()

	status.PeerLinksConnected, status.PeerLinksTotal = n.peerMesh.PeerLinkStatus()
	storageStats, _ := n.sm.Store().GetStorageStats()
	name := fmt.Sprintf("pbft-node%d", n.id)
	if r, ok := n.cfg.ReplicaByID(n.id); ok {
		name = r.Name
	}

	status.Name = name
	status.Network = n.netMetrics.Snapshot()
	status.Storage = storageStats
	status.LastPersistedSeq, _ = n.sm.Store().LastExecSeq()
	return status
}

func (n *Node) onClientDisconnect(conn *transport.Conn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if muxID, ok := n.connMuxIDs[conn]; ok {
		if cur, exists := n.clientConns[muxID]; exists && cur == conn {
			delete(n.clientConns, muxID)
		}
		delete(n.connMuxIDs, conn)
	}
}

func (n *Node) onClientMessage(conn *transport.Conn, env transport.Envelope) {
	if n.isSilent() {
		return
	}

	switch env.Type {
	case MsgTypeClientHello:
		var hello ClientHello
		if err := json.Unmarshal(env.Payload, &hello); err != nil || hello.MuxID == "" {
			return
		}
		n.mu.Lock()
		n.clientConns[hello.MuxID] = conn
		n.connMuxIDs[conn] = hello.MuxID
		n.mu.Unlock()
		readyPayload, err := json.Marshal(ClientReady{MuxID: hello.MuxID})
		if err == nil {
			conn.Send(transport.Envelope{Type: MsgTypeClientReady, Payload: readyPayload})
		}

	case MsgTypeRequest:
		var req ClientRequest
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return
		}
		if req.MuxID != "" {
			n.mu.Lock()
			if _, exists := n.clientConns[req.MuxID]; !exists {
				n.clientConns[req.MuxID] = conn
				n.connMuxIDs[conn] = req.MuxID
			}
			n.mu.Unlock()
		}
		n.handleClientRequest(req)

	case MsgTypeReplyRecovery:
		var recovery ReplyRecovery
		if err := json.Unmarshal(env.Payload, &recovery); err != nil || recovery.ClientID == "" || recovery.MuxID == "" || recovery.ReqID == "" {
			return
		}
		n.handleReplyRecovery(conn, recovery)
	}
}

func (n *Node) handleReplyRecovery(conn *transport.Conn, recovery ReplyRecovery) {
	key := reqKey(recovery.ClientID, recovery.ReqID)

	n.mu.Lock()
	n.clientConns[recovery.MuxID] = conn
	n.connMuxIDs[conn] = recovery.MuxID
	reply, hasReply := n.dedup[key]
	var retryPrePrepare *PrePrepare
	var retryPrePrepareTargets []int
	var retryCommit *Commit
	if !hasReply && n.cfg.PrimaryForView(n.view) == n.id {
		if seq, assigned := n.seqByReq[key]; assigned {
			retryPrePrepare, retryPrePrepareTargets, retryCommit = n.retryPrimaryEntryLocked(n.logs[seqKey{view: n.view, seq: seq}])
		}
	}
	n.mu.Unlock()

	if hasReply && reply.MuxID == recovery.MuxID {
		n.sendReplyToClient(reply)
		return
	}
	if retryPrePrepare != nil {
		for _, replicaID := range retryPrePrepareTargets {
			n.sendToPeer(replicaID, MsgTypePrePrepare, *retryPrePrepare)
		}
	}
	if retryCommit != nil {
		n.broadcastPeer(MsgTypeCommit, *retryCommit)
	}
}

func (n *Node) onP2PMessage(_ *transport.Conn, env transport.Envelope) {
	if n.isSilent() {
		return
	}

	switch env.Type {
	case MsgTypeRequest:
		var req ClientRequest
		if err := json.Unmarshal(env.Payload, &req); err == nil {
			n.handleClientRequest(req)
		}
	case MsgTypePrePrepare:
		var pp PrePrepare
		if err := json.Unmarshal(env.Payload, &pp); err == nil {
			n.handlePrePrepare(pp)
		}
	case MsgTypePrepare:
		var p Prepare
		if err := json.Unmarshal(env.Payload, &p); err == nil {
			n.handlePrepare(p)
		}
	case MsgTypeCommit:
		var c Commit
		if err := json.Unmarshal(env.Payload, &c); err == nil {
			n.handleCommit(c)
		}
	case MsgTypeCheckpoint:
		var cp Checkpoint
		if err := json.Unmarshal(env.Payload, &cp); err == nil {
			n.handleCheckpoint(cp)
		}
	case MsgTypeViewChange:
		var vc ViewChange
		if err := json.Unmarshal(env.Payload, &vc); err == nil {
			n.handleViewChange(vc)
		}
	case MsgTypeNewView:
		var nv NewView
		if err := json.Unmarshal(env.Payload, &nv); err == nil {
			n.handleNewView(nv)
		}
	}
}

func reqKey(clientID, reqID string) string {
	return clientID + "|" + reqID
}

func (n *Node) handleClientRequest(req ClientRequest) {
	if req.ClientID == "" || req.ReqID == "" {
		return
	}

	key := reqKey(req.ClientID, req.ReqID)
	digest := req.Digest()

	n.mu.Lock()
	if cached, ok := n.dedup[key]; ok {
		var retryPrePrepare *PrePrepare
		var retryPrePrepareTargets []int
		var retryCommit *Commit
		if n.cfg.PrimaryForView(n.view) == n.id {
			if seq, assigned := n.seqByReq[key]; assigned {
				entry := n.logs[seqKey{view: n.view, seq: seq}]
				retryPrePrepare, retryPrePrepareTargets, retryCommit = n.retryPrimaryEntryLocked(entry)
			}
		}
		n.mu.Unlock()
		n.sendReplyToClient(cached)
		if retryPrePrepare != nil {
			for _, replicaID := range retryPrePrepareTargets {
				n.sendToPeer(replicaID, MsgTypePrePrepare, *retryPrePrepare)
			}
		}
		if retryCommit != nil {
			n.broadcastPeer(MsgTypeCommit, *retryCommit)
		}
		return
	}

	if n.inViewChange {
		n.mu.Unlock()
		return
	}

	primaryID := n.cfg.PrimaryForView(n.view)
	if primaryID != n.id {
		// Backup received a client request (e.g., retry): forward to primary and arm timer.
		if _, exists := n.seqByReq[key]; !exists {
			if _, armed := n.pendingReqs[key]; !armed {
				n.pendingReqs[key] = time.Now()
			}
		}
		n.mu.Unlock()
		n.sendToPeer(primaryID, MsgTypeRequest, req)
		return
	}

	// Primary: avoid assigning duplicate sequence numbers to retries of an active request.
	if seq, exists := n.seqByReq[key]; exists {
		var retryPrePrepare *PrePrepare
		var retryPrePrepareTargets []int
		var retryCommit *Commit
		entry := n.logs[seqKey{view: n.view, seq: seq}]
		retryPrePrepare, retryPrePrepareTargets, retryCommit = n.retryPrimaryEntryLocked(entry)
		n.mu.Unlock()
		if retryPrePrepare != nil {
			for _, replicaID := range retryPrePrepareTargets {
				n.sendToPeer(replicaID, MsgTypePrePrepare, *retryPrePrepare)
			}
		}
		if retryCommit != nil {
			n.broadcastPeer(MsgTypeCommit, *retryCommit)
		}
		return
	}

	seq := n.nextSeq
	if seq > n.highWatermark {
		n.mu.Unlock()
		return
	}
	n.nextSeq++
	n.seqByReq[key] = seq

	pp := PrePrepare{
		View:      n.view,
		Seq:       seq,
		Digest:    digest,
		ReplicaID: n.id,
		Request:   req,
	}
	pp.Signature = crypto.Sign(n.keyPair.PrivateKey, pp.SigningBytes())

	entry := n.getOrCreateLogLocked(n.view, seq)
	entry.digest = digest
	entry.prePrepare = &pp
	entry.lastPrePrepareBroadcast = time.Now()

	commitMsg, newlyCommitted := n.maybeAdvancePreparedLocked(entry)
	n.mu.Unlock()

	if n.faultMode.Load().(FaultBehavior) == FaultEquivocate {
		// Byzantine primary sends a corrupted digest to half the backups for testing.
		for _, r := range n.cfg.Replicas {
			if r.ID == n.id {
				continue
			}
			msg := pp
			if r.ID%2 == 1 {
				msg.Digest = crypto.HashBytes([]byte("equivocated:" + digest))
				msg.Signature = crypto.Sign(n.keyPair.PrivateKey, msg.SigningBytes())
			}
			n.sendToPeer(r.ID, MsgTypePrePrepare, msg)
		}
		return
	}

	n.broadcastPeer(MsgTypePrePrepare, pp)
	if commitMsg != nil {
		n.broadcastPeer(MsgTypeCommit, *commitMsg)
	}
	if newlyCommitted {
		n.signalExecutor(seq)
	}
}

func (n *Node) handlePrePrepare(pp PrePrepare) {
	if !n.verifyPeerSig(pp.ReplicaID, pp.SigningBytes(), pp.Signature) {
		return
	}
	if pp.Request.Digest() != pp.Digest {
		return
	}

	n.mu.Lock()
	if n.inViewChange || pp.View != n.view {
		n.mu.Unlock()
		return
	}
	if pp.ReplicaID != n.cfg.PrimaryForView(pp.View) {
		n.mu.Unlock()
		return
	}
	if pp.Seq <= n.lowWatermark || pp.Seq > n.highWatermark {
		n.mu.Unlock()
		return
	}

	entry := n.getOrCreateLogLocked(pp.View, pp.Seq)
	if entry.prePrepare != nil {
		if entry.digest != pp.Digest {
			// Conflicting Pre-Prepare in same view & seq -> primary is Byzantine.
			newView := n.view + 1
			n.mu.Unlock()
			n.triggerViewChange(newView)
			return
		}
		// Persistent peer links retry queued TCP writes. A delayed duplicate
		// PrePrepare can still repair a lost vote, but rebroadcasting on every
		// primary retry creates an O(n^2) message burst at larger cluster sizes.
		// Rate-limit each replica's vote retransmission for this sequence.
		var prepareToBroadcast *Prepare
		var commitToBroadcast *Commit
		if n.id != pp.ReplicaID && time.Since(entry.lastVoteBroadcast) >= n.voteRetryInterval() {
			if prepare, exists := entry.prepares[n.id]; exists {
				prepareCopy := prepare
				prepareToBroadcast = &prepareCopy
			}
			if entry.prepared {
				if commit, exists := entry.commits[n.id]; exists {
					commitCopy := commit
					commitToBroadcast = &commitCopy
				}
			}
			if prepareToBroadcast != nil || commitToBroadcast != nil {
				entry.lastVoteBroadcast = time.Now()
			}
		}
		n.mu.Unlock()
		if prepareToBroadcast != nil {
			n.broadcastPeer(MsgTypePrepare, *prepareToBroadcast)
		}
		if commitToBroadcast != nil {
			n.broadcastPeer(MsgTypeCommit, *commitToBroadcast)
		}
		return
	}

	entry.digest = pp.Digest
	ppCopy := pp
	entry.prePrepare = &ppCopy
	rKey := reqKey(pp.Request.ClientID, pp.Request.ReqID)
	n.seqByReq[rKey] = pp.Seq
	delete(n.pendingReqs, rKey)

	var prepareMsg *Prepare
	if n.id != pp.ReplicaID {
		p := Prepare{
			View:      pp.View,
			Seq:       pp.Seq,
			Digest:    pp.Digest,
			ReplicaID: n.id,
		}
		p.Signature = crypto.Sign(n.keyPair.PrivateKey, p.SigningBytes())
		entry.prepares[n.id] = p
		entry.lastVoteBroadcast = time.Now()
		prepareMsg = &p
	}

	commitMsg, newlyCommitted := n.maybeAdvancePreparedLocked(entry)
	n.mu.Unlock()

	if prepareMsg != nil {
		n.broadcastPeer(MsgTypePrepare, *prepareMsg)
	}
	if commitMsg != nil {
		n.broadcastPeer(MsgTypeCommit, *commitMsg)
	}
	if newlyCommitted {
		n.signalExecutor(pp.Seq)
	}
}

func (n *Node) handlePrepare(p Prepare) {
	if !n.verifyPeerSig(p.ReplicaID, p.SigningBytes(), p.Signature) {
		return
	}

	n.mu.Lock()
	if n.inViewChange || p.View != n.view {
		n.mu.Unlock()
		return
	}
	if p.ReplicaID == n.cfg.PrimaryForView(p.View) {
		n.mu.Unlock()
		return
	}
	if p.Seq <= n.lowWatermark || p.Seq > n.highWatermark {
		n.mu.Unlock()
		return
	}

	entry := n.getOrCreateLogLocked(p.View, p.Seq)
	if accepted, exists := entry.prepares[p.ReplicaID]; exists {
		p = accepted
	} else {
		entry.prepares[p.ReplicaID] = p
	}

	commitMsg, newlyCommitted := n.maybeAdvancePreparedLocked(entry)
	n.mu.Unlock()

	if commitMsg != nil {
		n.broadcastPeer(MsgTypeCommit, *commitMsg)
	}
	if newlyCommitted {
		n.signalExecutor(p.Seq)
	}
}

func (n *Node) handleCommit(c Commit) {
	if !n.verifyPeerSig(c.ReplicaID, c.SigningBytes(), c.Signature) {
		return
	}

	n.mu.Lock()
	if n.inViewChange || c.View != n.view {
		n.mu.Unlock()
		return
	}
	if c.Seq <= n.lowWatermark || c.Seq > n.highWatermark {
		n.mu.Unlock()
		return
	}

	entry := n.getOrCreateLogLocked(c.View, c.Seq)
	if accepted, exists := entry.commits[c.ReplicaID]; exists {
		c = accepted
	} else {
		entry.commits[c.ReplicaID] = c
	}

	newlyCommitted := n.maybeAdvanceCommittedLocked(entry)
	n.mu.Unlock()

	if newlyCommitted {
		n.signalExecutor(c.Seq)
	}
}

func (n *Node) maybeAdvancePreparedLocked(entry *logEntry) (*Commit, bool) {
	if entry.prepared || entry.prePrepare == nil {
		return nil, false
	}

	matching := 0
	for _, p := range entry.prepares {
		if p.Digest == entry.digest && p.View == entry.view {
			matching++
		}
	}
	if matching < n.cfg.PrepareQuorum() {
		return nil, false
	}

	entry.prepared = true
	entry.lastVoteBroadcast = time.Now()
	c := Commit{
		View:      entry.view,
		Seq:       entry.seq,
		Digest:    entry.digest,
		ReplicaID: n.id,
	}
	c.Signature = crypto.Sign(n.keyPair.PrivateKey, c.SigningBytes())
	entry.commits[n.id] = c
	newlyCommitted := n.maybeAdvanceCommittedLocked(entry)
	return &c, newlyCommitted
}

func (n *Node) maybeAdvanceCommittedLocked(entry *logEntry) bool {
	if entry.committed || !entry.prepared || entry.prePrepare == nil {
		return false
	}

	matching := 0
	for _, c := range entry.commits {
		if c.Digest == entry.digest && c.View == entry.view {
			matching++
		}
	}
	if matching < n.cfg.CommitQuorum() {
		return false
	}

	entry.committed = true
	return true
}

// retryPrimaryEntryLocked targets replicas that have not yet sent a Prepare,
// which is the primary's acknowledgement that they accepted the PrePrepare.
// The caller must hold n.mu.
func (n *Node) retryPrimaryEntryLocked(entry *logEntry) (*PrePrepare, []int, *Commit) {
	if entry == nil {
		return nil, nil, nil
	}
	now := time.Now()
	var prePrepare *PrePrepare
	var prePrepareTargets []int
	if entry.prePrepare != nil && len(entry.commits) < n.cfg.N && now.Sub(entry.lastPrePrepareBroadcast) >= n.prePrepareRetryInterval() {
		for _, replica := range n.cfg.Replicas {
			if replica.ID == n.id {
				continue
			}
			if _, acknowledged := entry.prepares[replica.ID]; !acknowledged {
				prePrepareTargets = append(prePrepareTargets, replica.ID)
			}
		}
		if len(prePrepareTargets) > 0 {
			copy := *entry.prePrepare
			prePrepare = &copy
			entry.lastPrePrepareBroadcast = now
		}
	}
	var commit *Commit
	if entry.prepared && now.Sub(entry.lastVoteBroadcast) >= n.voteRetryInterval() {
		if ownCommit, exists := entry.commits[n.id]; exists {
			copy := ownCommit
			commit = &copy
			entry.lastVoteBroadcast = now
		}
	}
	return prePrepare, prePrepareTargets, commit
}

func (n *Node) signalExecutor(seq uint64) {
	select {
	case n.execCh <- seq:
	default:
	}
}

func (n *Node) execLoop() {
	for {
		select {
		case <-n.stopCh:
			return
		case <-n.execCh:
			n.drainExecutable()
		}
	}
}

func (n *Node) retryLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-n.stopCh:
			return
		case <-ticker.C:
			n.retryConsensusMessages()
		}
	}
}

func (n *Node) retryConsensusMessages() {
	type targetedPrePrepare struct {
		replicaID int
		message   PrePrepare
	}
	var prePrepares []targetedPrePrepare
	var prepares []Prepare
	var commits []Commit
	now := time.Now()

	n.mu.Lock()
	if n.inViewChange {
		n.mu.Unlock()
		return
	}
	for _, entry := range n.logs {
		if entry.prePrepare == nil || entry.view != n.view || len(entry.commits) >= n.cfg.N {
			continue
		}

		if n.cfg.PrimaryForView(entry.view) == n.id && now.Sub(entry.lastPrePrepareBroadcast) >= n.prePrepareRetryInterval() {
			targeted := false
			for _, replica := range n.cfg.Replicas {
				if replica.ID == n.id {
					continue
				}
				if _, acknowledged := entry.prepares[replica.ID]; !acknowledged {
					prePrepares = append(prePrepares, targetedPrePrepare{replicaID: replica.ID, message: *entry.prePrepare})
					targeted = true
				}
			}
			if targeted {
				entry.lastPrePrepareBroadcast = now
			}
		}

		if now.Sub(entry.lastVoteBroadcast) < n.voteRetryInterval() {
			continue
		}
		sentVote := false
		if ownPrepare, exists := entry.prepares[n.id]; exists {
			prepares = append(prepares, ownPrepare)
			sentVote = true
		}
		if entry.prepared {
			if ownCommit, exists := entry.commits[n.id]; exists {
				commits = append(commits, ownCommit)
				sentVote = true
			}
		}
		if sentVote {
			entry.lastVoteBroadcast = now
		}
	}
	n.mu.Unlock()

	for _, pp := range prePrepares {
		n.sendToPeer(pp.replicaID, MsgTypePrePrepare, pp.message)
	}
	for _, prepare := range prepares {
		n.broadcastPeer(MsgTypePrepare, prepare)
	}
	for _, commit := range commits {
		n.broadcastPeer(MsgTypeCommit, commit)
	}
}

func (n *Node) drainExecutable() {
	for {
		n.mu.Lock()
		targetSeq := n.lastExecSeq + 1
		entry := n.findCommittedEntryLocked(targetSeq)
		if entry == nil || entry.executed || entry.prePrepare == nil {
			n.mu.Unlock()
			return
		}
		req := entry.prePrepare.Request
		view := entry.view
		entry.executed = true
		n.lastExecSeq = targetSeq
		n.mu.Unlock()

		var appResp app.AppResponse
		if req.Operation.Method == "NOOP" {
			appResp = app.AppResponse{StatusCode: 200, Body: `{"status":"noop"}`}
		} else {
			execCtx := app.ExecutionContext{
				View:              view,
				Seq:               targetSeq,
				ClientID:          req.ClientID,
				ReqID:             req.ReqID,
				TimestampUnixNano: req.TimestampUnixNano,
			}
			appResp = n.sm.Execute(execCtx, req.Operation)
		}

		if n.faultMode.Load().(FaultBehavior) == FaultCorruptReply {
			appResp.Body = fmt.Sprintf(`{"corrupted":true,"replica_id":%d}`, n.id)
		}

		resultDigest := ComputeResultDigest(appResp)
		reply := Reply{
			View:         view,
			Seq:          targetSeq,
			ClientID:     req.ClientID,
			MuxID:        req.MuxID,
			ReqID:        req.ReqID,
			ReplicaID:    n.id,
			Response:     appResp,
			ResultDigest: resultDigest,
		}
		reply.Signature = crypto.Sign(n.keyPair.PrivateKey, reply.SigningBytes())

		rKey := reqKey(req.ClientID, req.ReqID)
		n.mu.Lock()
		n.dedup[rKey] = reply
		delete(n.pendingReqs, rKey)
		n.mu.Unlock()

		if req.Operation.Method != "NOOP" {
			n.sendReplyToClient(reply)
		}

		if n.cfg.CheckpointInterval > 0 && targetSeq%n.cfg.CheckpointInterval == 0 {
			n.emitCheckpoint(targetSeq, resultDigest)
		}
	}
}

func (n *Node) findCommittedEntryLocked(seq uint64) *logEntry {
	if e, ok := n.logs[seqKey{view: n.view, seq: seq}]; ok && e.committed {
		return e
	}
	for k, e := range n.logs {
		if k.seq == seq && e.committed {
			return e
		}
	}
	return nil
}

func (n *Node) sendReplyToClient(reply Reply) {
	if n.isSilent() {
		return
	}
	payload, err := json.Marshal(reply)
	if err != nil {
		return
	}
	env := transport.Envelope{
		Type:    MsgTypeReply,
		Payload: payload,
	}

	n.mu.Lock()
	conn := n.clientConns[reply.MuxID]
	n.mu.Unlock()

	if conn != nil {
		conn.Send(env)
	}
}

func (n *Node) emitCheckpoint(seq uint64, stateDigest string) {
	cp := Checkpoint{
		Seq:         seq,
		StateDigest: stateDigest,
		ReplicaID:   n.id,
	}
	cp.Signature = crypto.Sign(n.keyPair.PrivateKey, cp.SigningBytes())

	n.mu.Lock()
	if n.checkpoints[seq] == nil {
		n.checkpoints[seq] = make(map[int]Checkpoint)
	}
	n.checkpoints[seq][n.id] = cp
	n.maybeAdvanceWatermarkLocked(seq, stateDigest)
	n.mu.Unlock()

	n.broadcastPeer(MsgTypeCheckpoint, cp)
}

func (n *Node) handleCheckpoint(cp Checkpoint) {
	if !n.verifyPeerSig(cp.ReplicaID, cp.SigningBytes(), cp.Signature) {
		return
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	if cp.Seq <= n.lowWatermark {
		return
	}
	if n.checkpoints[cp.Seq] == nil {
		n.checkpoints[cp.Seq] = make(map[int]Checkpoint)
	}
	n.checkpoints[cp.Seq][cp.ReplicaID] = cp
	n.maybeAdvanceWatermarkLocked(cp.Seq, cp.StateDigest)
}

func (n *Node) maybeAdvanceWatermarkLocked(seq uint64, digest string) {
	if seq <= n.lowWatermark {
		return
	}
	// A stable checkpoint received from peers proves that they have executed
	// this sequence. It does not prove that this replica has applied it locally.
	// Keep this replica's log until its own bbolt-backed state machine has
	// executed through the checkpoint, otherwise drainExecutable can lose the
	// next committed entry and stop permanently.
	if seq > n.lastExecSeq {
		return
	}
	cps := n.checkpoints[seq]
	matching := make([]Checkpoint, 0, len(cps))
	for _, cp := range cps {
		if cp.StateDigest == digest {
			matching = append(matching, cp)
		}
	}
	if len(matching) < n.cfg.CommitQuorum() {
		return
	}

	wmWindow := n.cfg.WatermarkWindow
	if wmWindow < 1000 {
		wmWindow = 1000
	}

	n.lowWatermark = seq
	n.highWatermark = seq + wmWindow
	n.stableCps[seq] = matching

	for k := range n.logs {
		if k.seq <= seq {
			delete(n.logs, k)
		}
	}
	for s := range n.checkpoints {
		if s < seq {
			delete(n.checkpoints, s)
		}
	}
}

func (n *Node) watchdogLoop() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.Duration(n.cfg.ViewChangeTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	for {
		select {
		case <-n.stopCh:
			return
		case now := <-ticker.C:
			var triggerView uint64
			n.mu.Lock()
			if !n.inViewChange {
				for _, firstSeen := range n.pendingReqs {
					if now.Sub(firstSeen) >= timeout {
						triggerView = n.view + 1
						break
					}
				}
			}
			n.mu.Unlock()

			if triggerView > 0 {
				n.triggerViewChange(triggerView)
			}
		}
	}
}

func (n *Node) triggerViewChange(newView uint64) {
	n.mu.Lock()
	if newView <= n.view {
		n.mu.Unlock()
		return
	}
	n.inViewChange = true

	var preparedSet []PreparedProof
	for _, entry := range n.logs {
		if entry.seq > n.lowWatermark && entry.prepared && entry.prePrepare != nil {
			prepares := make([]Prepare, 0, len(entry.prepares))
			for _, p := range entry.prepares {
				if p.Digest == entry.digest {
					prepares = append(prepares, p)
				}
			}
			preparedSet = append(preparedSet, PreparedProof{
				PrePrepare: *entry.prePrepare,
				Prepares:   prepares,
			})
		}
	}

	vc := ViewChange{
		NewView:       newView,
		LastStableSeq: n.lowWatermark,
		Checkpoints:   n.stableCps[n.lowWatermark],
		PreparedSet:   preparedSet,
		ReplicaID:     n.id,
	}
	vc.Signature = crypto.Sign(n.keyPair.PrivateKey, vc.SigningBytes())

	if n.viewChanges[newView] == nil {
		n.viewChanges[newView] = make(map[int]ViewChange)
	}
	n.viewChanges[newView][n.id] = vc
	n.pendingReqs = make(map[string]time.Time)

	nv := n.maybeConstructNewViewLocked(newView)
	n.mu.Unlock()

	n.broadcastPeer(MsgTypeViewChange, vc)
	if nv != nil {
		n.broadcastPeer(MsgTypeNewView, *nv)
		n.handleNewView(*nv)
	}
}

func (n *Node) handleViewChange(vc ViewChange) {
	if !n.verifyPeerSig(vc.ReplicaID, vc.SigningBytes(), vc.Signature) {
		return
	}

	n.mu.Lock()
	if vc.NewView <= n.view {
		n.mu.Unlock()
		return
	}
	if n.viewChanges[vc.NewView] == nil {
		n.viewChanges[vc.NewView] = make(map[int]ViewChange)
	}
	n.viewChanges[vc.NewView][vc.ReplicaID] = vc

	// If f+1 distinct replicas request a higher view, join the view change.
	if !n.inViewChange && len(n.viewChanges[vc.NewView]) >= n.cfg.F+1 {
		targetView := vc.NewView
		n.mu.Unlock()
		n.triggerViewChange(targetView)
		return
	}

	nv := n.maybeConstructNewViewLocked(vc.NewView)
	n.mu.Unlock()

	if nv != nil {
		n.broadcastPeer(MsgTypeNewView, *nv)
		n.handleNewView(*nv)
	}
}

func (n *Node) maybeConstructNewViewLocked(newView uint64) *NewView {
	if n.cfg.PrimaryForView(newView) != n.id {
		return nil
	}
	vcs := n.viewChanges[newView]
	if len(vcs) < n.cfg.CommitQuorum() {
		return nil
	}

	vcList := make([]ViewChange, 0, len(vcs))
	var minS, maxS uint64
	highestPrepared := make(map[uint64]PreparedProof)

	for _, vc := range vcs {
		vcList = append(vcList, vc)
		if vc.LastStableSeq > minS {
			minS = vc.LastStableSeq
		}
		for _, proof := range vc.PreparedSet {
			s := proof.PrePrepare.Seq
			if s > maxS {
				maxS = s
			}
			prev, exists := highestPrepared[s]
			if !exists || proof.PrePrepare.View > prev.PrePrepare.View {
				highestPrepared[s] = proof
			}
		}
	}

	var prePrepares []PrePrepare
	for s := minS + 1; s <= maxS; s++ {
		var pp PrePrepare
		if proof, ok := highestPrepared[s]; ok {
			pp = PrePrepare{
				View:      newView,
				Seq:       s,
				Digest:    proof.PrePrepare.Digest,
				ReplicaID: n.id,
				Request:   proof.PrePrepare.Request,
			}
		} else {
			noopReq := ClientRequest{
				ClientID: "pbft-system",
				ReqID:    fmt.Sprintf("noop-%d-%d", newView, s),
				Operation: app.AppRequest{
					Method: "NOOP",
					Path:   "/noop",
				},
			}
			pp = PrePrepare{
				View:      newView,
				Seq:       s,
				Digest:    noopReq.Digest(),
				ReplicaID: n.id,
				Request:   noopReq,
			}
		}
		pp.Signature = crypto.Sign(n.keyPair.PrivateKey, pp.SigningBytes())
		prePrepares = append(prePrepares, pp)
	}

	nv := &NewView{
		NewView:     newView,
		MinS:        minS,
		MaxS:        maxS,
		ViewChanges: vcList,
		PrePrepares: prePrepares,
		ReplicaID:   n.id,
	}
	nv.Signature = crypto.Sign(n.keyPair.PrivateKey, nv.SigningBytes())
	return nv
}

func (n *Node) handleNewView(nv NewView) {
	if !n.verifyPeerSig(nv.ReplicaID, nv.SigningBytes(), nv.Signature) {
		return
	}
	if nv.ReplicaID != n.cfg.PrimaryForView(nv.NewView) {
		return
	}
	if len(nv.ViewChanges) < n.cfg.CommitQuorum() {
		return
	}

	n.mu.Lock()
	if nv.NewView <= n.view && !n.inViewChange {
		n.mu.Unlock()
		return
	}

	n.view = nv.NewView
	n.inViewChange = false
	// Reset uncommitted request-to-seq mappings from the old view; dedup still prevents re-execution.
	n.seqByReq = make(map[string]uint64)
	if nv.MaxS+1 > n.nextSeq {
		n.nextSeq = nv.MaxS + 1
	}
	if n.lastExecSeq+1 > n.nextSeq {
		n.nextSeq = n.lastExecSeq + 1
	}

	var toBroadcast []Prepare
	for _, pp := range nv.PrePrepares {
		if pp.Seq <= n.lowWatermark {
			continue
		}
		entry := n.getOrCreateLogLocked(nv.NewView, pp.Seq)
		ppCopy := pp
		entry.digest = pp.Digest
		entry.prePrepare = &ppCopy
		if pp.Request.ClientID != "" && pp.Request.ReqID != "" {
			n.seqByReq[reqKey(pp.Request.ClientID, pp.Request.ReqID)] = pp.Seq
		}
		if n.id != nv.ReplicaID {
			p := Prepare{
				View:      nv.NewView,
				Seq:       pp.Seq,
				Digest:    pp.Digest,
				ReplicaID: n.id,
			}
			p.Signature = crypto.Sign(n.keyPair.PrivateKey, p.SigningBytes())
			entry.prepares[n.id] = p
			toBroadcast = append(toBroadcast, p)
		}
	}
	n.mu.Unlock()

	for _, p := range toBroadcast {
		n.broadcastPeer(MsgTypePrepare, p)
	}
	log.Printf("[node %d] entered view %d (primary=%d, next_seq=%d)", n.id, nv.NewView, nv.ReplicaID, n.nextSeq)
}

func (n *Node) getOrCreateLogLocked(view, seq uint64) *logEntry {
	k := seqKey{view: view, seq: seq}
	entry, exists := n.logs[k]
	if !exists {
		entry = &logEntry{
			view:     view,
			seq:      seq,
			prepares: make(map[int]Prepare),
			commits:  make(map[int]Commit),
		}
		n.logs[k] = entry
	}
	return entry
}

func (n *Node) verifyPeerSig(replicaID int, payload, sig []byte) bool {
	pub, ok := n.peerPubs[replicaID]
	if !ok {
		return false
	}
	return crypto.Verify(pub, payload, sig)
}

func (n *Node) broadcastPeer(msgType string, payloadObj interface{}) {
	if n.isSilent() {
		return
	}
	raw, err := json.Marshal(payloadObj)
	if err != nil {
		return
	}
	n.peerMesh.Broadcast(transport.Envelope{
		Type:    msgType,
		Payload: raw,
	})
}

func (n *Node) prePrepareRetryInterval() time.Duration {
	interval := time.Duration(n.cfg.ViewChangeTimeoutMs/3) * time.Millisecond
	if interval < time.Second {
		return time.Second
	}
	const maxInterval = 2 * time.Second
	if interval > maxInterval {
		return maxInterval
	}
	return interval
}

func (n *Node) voteRetryInterval() time.Duration {
	return 10 * time.Second
}

func (n *Node) sendToPeer(targetID int, msgType string, payloadObj interface{}) {
	if n.isSilent() {
		return
	}
	raw, err := json.Marshal(payloadObj)
	if err != nil {
		return
	}
	n.peerMesh.Send(targetID, transport.Envelope{
		Type:    msgType,
		Payload: raw,
	})
}
