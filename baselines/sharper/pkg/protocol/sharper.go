package protocol

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/transport"
)

// FaultBehavior is used by tests and development tools to model Byzantine replicas.
type FaultBehavior string

const (
	FaultNone         FaultBehavior = "none"
	FaultSilent       FaultBehavior = "silent"
	FaultCorruptReply FaultBehavior = "corrupt_reply"
	FaultEquivocate   FaultBehavior = "equivocate"
)

type seqKey struct { view, seq uint64 }

type intraEntry struct {
	view      uint64
	seq       uint64
	digest    string
	request   ClientRequest
	prepares  map[int]Prepare
	commits   map[int]Commit
	prepared  bool
	committed bool
	executed  bool
}

type crossEntry struct {
	proposal     CrossPropose
	seqVector    []uint64
	seqKnown     map[int]bool
	retiredLocal map[int]map[uint64]bool
	accepts      map[int]map[int]CrossAccept
	commits      map[int]map[int]CrossCommit
	started      bool
	waiting      bool
	acceptedAll  bool
	committed    bool
	executed     bool
	lastProgress time.Time
	conflictSince time.Time
	retireDigest string
	retireSeq    uint64
}

// Node is one SharPer replica. Each node belongs to one cluster and only executes
// transactions whose target set includes that cluster.
type Node struct {
	id       int
	shardID  int
	localID  int
	cfg      *config.ClusterConfig
	keyPair  *crypto.KeyPair
	peerPubs map[int]ed25519.PublicKey
	sm       *app.StateMachine

	p2pServer    *transport.Server
	clientServer *transport.Server
	peerMesh     *transport.PeerMesh
	netMetrics   *transport.Metrics

	mu             sync.Mutex
	view           uint64
	nextSeq        uint64
	lastExecSeq    uint64
	inViewChange   bool
	logs           map[seqKey]*intraEntry
	intraBySeq     map[uint64]*intraEntry
	seqByReq       map[string]uint64
	dedup          map[string]Reply
	pendingReqs    map[string]time.Time
	viewChanges    map[uint64]map[int]ViewChange
	clientConns    map[string]*transport.Conn
	connMuxIDs     map[*transport.Conn]string
	crossByReq     map[string]*crossEntry
	crossBySeq     map[uint64]*crossEntry
	retiredSlots   map[uint64]bool
	pendingAccepts map[string][]CrossAccept
	pendingSupers  map[string][]CrossSuperAccept

	execWake chan struct{}
	execMu   sync.Mutex
	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	fault    atomic.Value
}

// NewNode binds one flattened replica ID to the SharPer cluster configuration.
func NewNode(id int, cfg *config.ClusterConfig, sm *app.StateMachine, p2pListenAddr, clientListenAddr string) (*Node, error) {
	if err := cfg.Validate(); err != nil { return nil, err }
	r, ok := cfg.GetReplica(id)
	if !ok { return nil, fmt.Errorf("replica id %d is not in the cluster config", id) }
	peerPubs := make(map[int]ed25519.PublicKey, len(cfg.Replicas))
	var selfKey *crypto.KeyPair
	for _, peer := range cfg.Replicas {
		kp, err := crypto.DeriveReplicaKeyPair(cfg.ClusterName, peer.ID)
		if err != nil { return nil, err }
		pub := kp.PublicKey
		if peer.PublicKey != "" {
			pub, err = crypto.DecodePublicKey(peer.PublicKey)
			if err != nil { return nil, fmt.Errorf("replica %d public key: %w", peer.ID, err) }
		}
		peerPubs[peer.ID] = pub
		if peer.ID == id { selfKey = kp }
	}
	if selfKey == nil { return nil, fmt.Errorf("missing key for replica %d", id) }
	lastExec, err := sm.Store().LastExecSeq()
	if err != nil { return nil, fmt.Errorf("read shard %d last_exec_seq: %w", r.ShardID, err) }
	n := &Node{
		id: id, shardID: r.ShardID, localID: r.LocalID, cfg: cfg, keyPair: selfKey,
		peerPubs: peerPubs, sm: sm, netMetrics: &transport.Metrics{}, nextSeq: lastExec + 1,
		lastExecSeq: lastExec, logs: make(map[seqKey]*intraEntry), intraBySeq: make(map[uint64]*intraEntry),
		seqByReq: make(map[string]uint64), dedup: make(map[string]Reply), pendingReqs: make(map[string]time.Time),
		viewChanges: make(map[uint64]map[int]ViewChange), clientConns: make(map[string]*transport.Conn),
		connMuxIDs: make(map[*transport.Conn]string), crossByReq: make(map[string]*crossEntry),
		crossBySeq: make(map[uint64]*crossEntry), retiredSlots: make(map[uint64]bool),
		pendingAccepts: make(map[string][]CrossAccept), pendingSupers: make(map[string][]CrossSuperAccept),
		execWake: make(chan struct{}, 1), stopCh: make(chan struct{}),
	}
	n.fault.Store(FaultNone)
	ps, err := transport.NewServer(p2pListenAddr, n.netMetrics, n.onP2PMessage, nil)
	if err != nil { return nil, fmt.Errorf("listen on P2P: %w", err) }
	cs, err := transport.NewServer(clientListenAddr, n.netMetrics, n.onClientMessage, n.onClientDisconnect)
	if err != nil { ps.Stop(); return nil, fmt.Errorf("listen for clients: %w", err) }
	n.p2pServer, n.clientServer = ps, cs
	peerAddrs := make(map[int]string, len(cfg.Replicas))
	for _, peer := range cfg.Replicas { peerAddrs[peer.ID] = peer.P2PAddr() }
	n.peerMesh = transport.NewPeerMesh(id, peerAddrs, n.netMetrics)
	return n, nil
}

func (n *Node) Start() {
	n.wg.Add(3)
	go func() { defer n.wg.Done(); n.p2pServer.Serve() }()
	go func() { defer n.wg.Done(); n.clientServer.Serve() }()
	go func() { defer n.wg.Done(); n.execLoop() }()
	n.wg.Add(1)
	go func() { defer n.wg.Done(); n.watchdogLoop() }()
}

func (n *Node) Stop() {
	n.stopOnce.Do(func() {
		close(n.stopCh)
		n.p2pServer.Stop()
		n.clientServer.Stop()
		n.peerMesh.Close()
	})
	n.wg.Wait()
}

func (n *Node) P2PAddr() string    { return n.p2pServer.Addr() }
func (n *Node) ClientAddr() string { return n.clientServer.Addr() }
func (n *Node) SetFaultMode(mode FaultBehavior) { n.fault.Store(mode) }
func (n *Node) isSilent() bool { return n.fault.Load().(FaultBehavior) == FaultSilent }

func (n *Node) Status() NodeStatus {
	n.mu.Lock()
	view, next, last, inVC := n.view, n.nextSeq, n.lastExecSeq, n.inViewChange
	n.mu.Unlock()
	r, _ := n.cfg.GetReplica(n.id)
	storage, _ := n.sm.Store().GetStorageStats()
	return NodeStatus{
		ReplicaID: n.id, ShardID: n.shardID, LocalID: n.localID, Name: r.Name,
		NumShards: n.cfg.NumShards, NodesPerShard: n.cfg.NodesPerShard, FPerShard: n.cfg.FPerShard,
		View: view, IsPrimary: n.cfg.PrimaryGlobalID(n.shardID, view) == n.id,
		NextSeq: next, LastExecSeq: last, InViewChange: inVC,
		Network: n.netMetrics.Snapshot(), Storage: storage,
	}
}

func (n *Node) onClientDisconnect(conn *transport.Conn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if muxID, ok := n.connMuxIDs[conn]; ok {
		if current := n.clientConns[muxID]; current == conn { delete(n.clientConns, muxID) }
		delete(n.connMuxIDs, conn)
	}
}

func (n *Node) onClientMessage(conn *transport.Conn, env transport.Envelope) {
	if n.isSilent() { return }
	switch env.Type {
	case MsgTypeClientHello:
		var hello ClientHello
		if json.Unmarshal(env.Payload, &hello) != nil || hello.MuxID == "" { return }
		n.mu.Lock(); n.clientConns[hello.MuxID] = conn; n.connMuxIDs[conn] = hello.MuxID; n.mu.Unlock()
	case MsgTypeRequest:
		var req ClientRequest
		if json.Unmarshal(env.Payload, &req) != nil { return }
		if req.MuxID != "" {
			n.mu.Lock()
			if n.clientConns[req.MuxID] == nil { n.clientConns[req.MuxID] = conn; n.connMuxIDs[conn] = req.MuxID }
			n.mu.Unlock()
		}
		n.handleClientRequest(req)
	}
}

func (n *Node) onP2PMessage(_ *transport.Conn, env transport.Envelope) {
	if n.isSilent() { return }
	switch env.Type {
	case MsgTypeRequest:
		var req ClientRequest
		if json.Unmarshal(env.Payload, &req) == nil { n.handleClientRequest(req) }
	case MsgTypePrePrepare:
		var message PrePrepare
		if json.Unmarshal(env.Payload, &message) == nil { n.handlePrePrepare(message) }
	case MsgTypePrepare:
		var message Prepare
		if json.Unmarshal(env.Payload, &message) == nil { n.handlePrepare(message) }
	case MsgTypeCommit:
		var message Commit
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCommit(message) }
	case MsgTypeCrossPropose:
		var message CrossPropose
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCrossPropose(message) }
	case MsgTypeCrossSuperPropose:
		var message CrossSuperPropose
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCrossPropose(message.CrossPropose) }
	case MsgTypeCrossAccept:
		var message CrossAccept
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCrossAccept(message) }
	case MsgTypeCrossSuperAccept:
		var message CrossSuperAccept
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCrossSuperAccept(message) }
	case MsgTypeCrossCommit:
		var message CrossCommit
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCrossCommit(message) }
	case MsgTypeAcceptQuery:
		var message AcceptQuery
		if json.Unmarshal(env.Payload, &message) == nil { n.handleAcceptQuery(message) }
	case MsgTypeCommitQuery:
		var message CommitQuery
		if json.Unmarshal(env.Payload, &message) == nil { n.handleCommitQuery(message) }
	case MsgTypeFailureQuery:
		var message FailureQuery
		if json.Unmarshal(env.Payload, &message) == nil && message.ShardID == n.shardID &&
			n.replicaInShard(message.ReplicaID, message.ShardID) && n.verifyPeerSig(message.ReplicaID, message.SigningBytes(), message.Signature) {
			n.triggerViewChange(message.NewView)
		}
	case MsgTypeViewChange:
		var message ViewChange
		if json.Unmarshal(env.Payload, &message) == nil { n.handleViewChange(message) }
	case MsgTypeNewPrimary:
		var message NewPrimary
		if json.Unmarshal(env.Payload, &message) == nil { n.handleNewPrimary(message) }
	}
}

func reqKey(clientID, reqID string) string { return clientID + "\x00" + reqID }

func (n *Node) handleClientRequest(req ClientRequest) {
	if req.ClientID == "" || req.ReqID == "" || req.MuxID == "" { return }
	key := reqKey(req.ClientID, req.ReqID)
	clientKey, err := crypto.DeriveClientKeyPair(req.ClientID)
	if err != nil || !crypto.Verify(clientKey.PublicKey, req.SigningBytes(), req.Signature) { return }
	targets, err := n.normalizeTargets(req.TargetShards)
	if err != nil || !equalInts(targets, req.TargetShards) || !containsInt(targets, n.shardID) || !containsInt(targets, req.InitiatorShard) { return }

	n.mu.Lock()
	if cached, exists := n.dedup[key]; exists {
		cached.MuxID = req.MuxID
		cached.Signature = crypto.Sign(n.keyPair.PrivateKey, cached.SigningBytes())
		n.mu.Unlock(); n.sendReplyToClient(cached); return
	}
	if n.inViewChange { n.mu.Unlock(); return }
	primaryID := n.cfg.PrimaryGlobalID(req.InitiatorShard, n.view)
	if primaryID != n.id {
		if _, armed := n.pendingReqs[key]; !armed { n.pendingReqs[key] = time.Now() }
		n.mu.Unlock()
		scope := ScopeIntraShard
		if len(targets) > 1 { scope = ScopeCrossShard }
		n.sendToPeer(primaryID, MsgTypeRequest, req, scope)
		return
	}
	if _, exists := n.seqByReq[key]; exists { n.mu.Unlock(); return }
	if len(targets) == 1 && req.InitiatorShard == n.shardID {
		n.startIntraRequestLocked(req, key)
		n.mu.Unlock()
		return
	}
	if n.fault.Load().(FaultBehavior) == FaultEquivocate {
		view := n.view + 1
		n.mu.Unlock(); n.triggerViewChange(view); return
	}
	n.startCrossRequestLocked(req, key, targets)
	n.mu.Unlock()
}

func (n *Node) startIntraRequestLocked(req ClientRequest, key string) {
	seq := n.nextSeq
	n.nextSeq++
	n.seqByReq[key] = seq
	pp := PrePrepare{View: n.view, Seq: seq, Digest: req.Digest(), ShardID: n.shardID, ReplicaID: n.id, Request: req}
	pp.Signature = crypto.Sign(n.keyPair.PrivateKey, pp.SigningBytes())
	e := n.getOrCreateIntraLocked(pp.View, pp.Seq)
	e.digest, e.request = pp.Digest, req
	n.intraBySeq[seq] = e
	n.pendingReqs[key] = time.Now()
	prep := n.makePrepareLocked(e)
	commit := n.maybeAdvanceIntraLocked(e)
	if n.fault.Load().(FaultBehavior) == FaultEquivocate {
		for _, r := range n.cfg.ReplicasInShard(n.shardID) {
			if r.ID == n.id { continue }
			bad := pp
			if r.LocalID%2 == 1 { bad.Digest = crypto.HashBytes([]byte("equivocated:" + pp.Digest)); bad.Signature = crypto.Sign(n.keyPair.PrivateKey, bad.SigningBytes()) }
			n.sendToPeer(r.ID, MsgTypePrePrepare, bad, ScopeIntraShard)
		}
		return
	}
	n.broadcastShard(MsgTypePrePrepare, pp, n.shardID)
	n.broadcastShard(MsgTypePrepare, prep, n.shardID)
	if commit != nil { n.broadcastShard(MsgTypeCommit, *commit, n.shardID) }
	if e.committed { n.signalExecutor() }
}

func (n *Node) handlePrePrepare(pp PrePrepare) {
	if pp.ShardID != n.shardID || !n.replicaInShard(pp.ReplicaID, n.shardID) || !n.verifyPeerSig(pp.ReplicaID, pp.SigningBytes(), pp.Signature) { return }
	if pp.ReplicaID != n.cfg.PrimaryGlobalID(pp.ShardID, pp.View) { return }
	if pp.Request.Digest() != pp.Digest {
		n.triggerViewChange(n.currentView()+1)
		return
	}
	targets, err := n.normalizeTargets(pp.Request.TargetShards)
	if err != nil || len(targets) != 1 || targets[0] != n.shardID { return }
	n.mu.Lock()
	if n.inViewChange || pp.View != n.view || pp.ReplicaID != n.cfg.PrimaryGlobalID(n.shardID, pp.View) || pp.Seq <= n.lastExecSeq {
		n.mu.Unlock(); return
	}
	e := n.getOrCreateIntraLocked(pp.View, pp.Seq)
	if e.digest != "" && e.digest != pp.Digest { next := n.view + 1; n.mu.Unlock(); n.triggerViewChange(next); return }
	e.digest, e.request = pp.Digest, pp.Request
	n.intraBySeq[pp.Seq] = e
	if pp.Seq >= n.nextSeq { n.nextSeq = pp.Seq + 1 }
	key := reqKey(pp.Request.ClientID, pp.Request.ReqID)
	n.seqByReq[key] = pp.Seq
	delete(n.pendingReqs, key)
	prep := n.makePrepareLocked(e)
	commit := n.maybeAdvanceIntraLocked(e)
	committed := e.committed
	n.mu.Unlock()
	n.broadcastShard(MsgTypePrepare, prep, n.shardID)
	if commit != nil { n.broadcastShard(MsgTypeCommit, *commit, n.shardID) }
	if committed { n.signalExecutor() }
}

func (n *Node) makePrepareLocked(e *intraEntry) Prepare {
	p := Prepare{View: e.view, Seq: e.seq, Digest: e.digest, ShardID: n.shardID, ReplicaID: n.id}
	p.Signature = crypto.Sign(n.keyPair.PrivateKey, p.SigningBytes())
	e.prepares[n.id] = p
	return p
}

func (n *Node) handlePrepare(p Prepare) {
	if p.ShardID != n.shardID || !n.replicaInShard(p.ReplicaID, n.shardID) || !n.verifyPeerSig(p.ReplicaID, p.SigningBytes(), p.Signature) { return }
	n.mu.Lock()
	e := n.logs[seqKey{view: p.View, seq: p.Seq}]
	if e == nil || e.digest != p.Digest { n.mu.Unlock(); return }
	e.prepares[p.ReplicaID] = p
	commit := n.maybeAdvanceIntraLocked(e)
	committed := e.committed
	n.mu.Unlock()
	if commit != nil { n.broadcastShard(MsgTypeCommit, *commit, n.shardID) }
	if committed { n.signalExecutor() }
}

func (n *Node) maybeAdvanceIntraLocked(e *intraEntry) *Commit {
	if !e.prepared && len(e.prepares) >= n.cfg.PrepareQuorum() {
		e.prepared = true
		c := Commit{View: e.view, Seq: e.seq, Digest: e.digest, ShardID: n.shardID, ReplicaID: n.id}
		c.Signature = crypto.Sign(n.keyPair.PrivateKey, c.SigningBytes())
		e.commits[n.id] = c
		return &c
	}
	return nil
}

func (n *Node) handleCommit(c Commit) {
	if c.ShardID != n.shardID || !n.replicaInShard(c.ReplicaID, n.shardID) || !n.verifyPeerSig(c.ReplicaID, c.SigningBytes(), c.Signature) { return }
	n.mu.Lock()
	e := n.logs[seqKey{view: c.View, seq: c.Seq}]
	if e == nil || e.digest != c.Digest { n.mu.Unlock(); return }
	e.commits[c.ReplicaID] = c
	if e.prepared && !e.committed && len(e.commits) >= n.cfg.CommitQuorum() { e.committed = true }
	committed := e.committed
	n.mu.Unlock()
	if committed { n.signalExecutor() }
}

func (n *Node) getOrCreateIntraLocked(view, seq uint64) *intraEntry {
	k := seqKey{view: view, seq: seq}
	e := n.logs[k]
	if e == nil {
		e = &intraEntry{view: view, seq: seq, prepares: make(map[int]Prepare), commits: make(map[int]Commit)}
		n.logs[k] = e
	}
	return e
}

func (n *Node) startCrossRequestLocked(req ClientRequest, key string, targets []int) {
	seq := n.nextSeq
	n.nextSeq++
	n.seqByReq[key] = seq
	p := CrossPropose{View: n.view, InitiatorShard: req.InitiatorShard, InitiatorSeq: seq,
		TargetShards: append([]int(nil), targets...), Digest: req.Digest(), Request: req, ReplicaID: n.id}
	p.Signature = crypto.Sign(n.keyPair.PrivateKey, p.SigningBytes())
	e := n.newCrossEntryLocked(p)
	e.seqVector[targetIndex(targets, req.InitiatorShard)] = seq
	e.seqKnown[req.InitiatorShard] = true
	n.pendingReqs[key] = time.Now()

	// Propose directly to every involved cluster. The local primary then reserves
	// its own slot and broadcasts the authoritative per-cluster sequence.
	if n.cfg.ConflictMode == "super" {
		n.broadcastTargets(MsgTypeCrossSuperPropose, CrossSuperPropose{CrossPropose: p}, targets)
	} else {
		n.broadcastTargets(MsgTypeCrossPropose, p, targets)
	}
	n.startCrossLocalLocked(e, seq)
}

func (n *Node) handleCrossPropose(p CrossPropose) {
	if p.Digest != p.Request.Digest() || !n.verifyPeerSig(p.ReplicaID, p.SigningBytes(), p.Signature) { return }
	targets, err := n.normalizeTargets(p.TargetShards)
	if err != nil || len(targets) < 2 || !equalInts(targets, p.TargetShards) || !containsInt(targets, n.shardID) || p.Request.Digest() != p.Digest { return }
	clientKey, err := crypto.DeriveClientKeyPair(p.Request.ClientID)
	if err != nil || !crypto.Verify(clientKey.PublicKey, p.Request.SigningBytes(), p.Request.Signature) { return }
	if !containsInt(targets, p.InitiatorShard) || p.ReplicaID != n.cfg.PrimaryGlobalID(p.InitiatorShard, p.View) { return }

	key := reqKey(p.Request.ClientID, p.Request.ReqID)
	pendingKey := crossKeyFromFields(p.InitiatorShard, p.InitiatorSeq, p.Digest)
	n.mu.Lock()
	e := n.newCrossEntryLocked(p)
	if e.committed || e.executed { n.mu.Unlock(); return }
	e.lastProgress = time.Now()
	isLocalPrimary := n.cfg.PrimaryGlobalID(n.shardID, n.view) == n.id
	if !isLocalPrimary && !e.started { n.pendingReqs[key] = time.Now() }
	if isLocalPrimary && !e.started && !e.waiting {
		preferred := uint64(0)
		if n.shardID == p.InitiatorShard { preferred = p.InitiatorSeq }
		n.startCrossLocalLocked(e, preferred)
	}
	pendingAccepts := append([]CrossAccept(nil), n.pendingAccepts[pendingKey]...)
	pendingSupers := append([]CrossSuperAccept(nil), n.pendingSupers[pendingKey]...)
	delete(n.pendingAccepts, pendingKey)
	delete(n.pendingSupers, pendingKey)
	n.mu.Unlock()
	for _, msg := range pendingSupers { n.handleCrossSuperAccept(msg) }
	for _, msg := range pendingAccepts { n.handleCrossAccept(msg) }
}

func (n *Node) newCrossEntryLocked(p CrossPropose) *crossEntry {
	key := reqKey(p.Request.ClientID, p.Request.ReqID)
	if current := n.crossByReq[key]; current != nil {
		if current.proposal.Digest == p.Digest && current.proposal.InitiatorSeq != p.InitiatorSeq && current.waiting && !current.acceptedAll {
			current.proposal = p
			current.seqVector = make([]uint64, len(p.TargetShards))
			current.seqKnown = make(map[int]bool)
			if current.retiredLocal == nil { current.retiredLocal = make(map[int]map[uint64]bool) }
			current.accepts = make(map[int]map[int]CrossAccept)
			current.commits = make(map[int]map[int]CrossCommit)
			current.started, current.waiting = false, false
			current.conflictSince = time.Time{}
			current.lastProgress = time.Now()
			return current
		}
		return current
	}
	e := &crossEntry{
		proposal: p, seqVector: make([]uint64, len(p.TargetShards)), seqKnown: make(map[int]bool),
		retiredLocal: make(map[int]map[uint64]bool),
		accepts: make(map[int]map[int]CrossAccept), commits: make(map[int]map[int]CrossCommit),
		lastProgress: time.Now(),
	}
	n.crossByReq[key] = e
	return e
}

// startCrossLocalLocked applies Algorithm 4's conflict priority at the local
// primary. It emits a primary-signed slot certificate before replicas vote.
func (n *Node) startCrossLocalLocked(e *crossEntry, preferredSeq uint64) {
	if e.started || e.committed || n.cfg.PrimaryGlobalID(n.shardID, n.view) != n.id { return }
	retireDigest, retireSeq := e.retireDigest, e.retireSeq
	for _, other := range n.crossByReq {
		if other == e || other.committed || other.executed || !overlapsCross(e.proposal.TargetShards, other.proposal.TargetShards) { continue }
		blocksAsActive := other.started
		blocksAsQueued := other.waiting && compareCrossPriority(other.proposal, e.proposal) < 0
		if blocksAsActive || blocksAsQueued {
			e.waiting = true
			if e.conflictSince.IsZero() { e.conflictSince = time.Now() }
			return
		}
	}
	e.retireDigest, e.retireSeq = "", 0

	seq := preferredSeq
	if seq == 0 || seq <= n.lastExecSeq {
		seq = n.nextSeq
	}
	if seq >= n.nextSeq { n.nextSeq = seq + 1 }
	idx := targetIndex(e.proposal.TargetShards, n.shardID)
	if idx < 0 { return }
	e.seqVector[idx] = seq
	e.seqKnown[n.shardID] = true
	e.started, e.waiting = true, false
	e.conflictSince = time.Time{}
	e.lastProgress = time.Now()
	delete(n.pendingReqs, reqKey(e.proposal.Request.ClientID, e.proposal.Request.ReqID))
	n.crossBySeq[seq] = e

	super := CrossSuperAccept{View: n.view, InitiatorShard: e.proposal.InitiatorShard,
		InitiatorSeq: e.proposal.InitiatorSeq, ShardID: n.shardID, LocalSeq: seq,
		TargetShards: append([]int(nil), e.proposal.TargetShards...), Digest: e.proposal.Digest,
		RetireDigest: retireDigest, RetireSeq: retireSeq, ReplicaID: n.id}
	super.Signature = crypto.Sign(n.keyPair.PrivateKey, super.SigningBytes())
	e.retireDigest, e.retireSeq = "", 0
	n.applySuperAcceptLocked(e, super)
	n.broadcastTargets(MsgTypeCrossSuperAccept, super, e.proposal.TargetShards)
	n.emitCrossAcceptLocked(e, seq)
}

func (n *Node) handleCrossSuperAccept(a CrossSuperAccept) {
	if !n.replicaInShard(a.ReplicaID, a.ShardID) || a.ReplicaID != n.cfg.PrimaryGlobalID(a.ShardID, a.View) || !n.verifyPeerSig(a.ReplicaID, a.SigningBytes(), a.Signature) { return }
	key := crossKeyFromFields(a.InitiatorShard, a.InitiatorSeq, a.Digest)
	n.mu.Lock()
	e := n.findCrossEntryLocked(a.InitiatorShard, a.InitiatorSeq, a.Digest)
	if e == nil {
		n.pendingSupers[key] = append(n.pendingSupers[key], a)
		n.mu.Unlock(); return
	}
	if !containsInt(e.proposal.TargetShards, a.ShardID) || !equalInts(a.TargetShards, e.proposal.TargetShards) { n.mu.Unlock(); return }
	if e.retiredLocal[a.ShardID] != nil && e.retiredLocal[a.ShardID][a.LocalSeq] { n.mu.Unlock(); return }
	n.applySuperAcceptLocked(e, a)
	var own *CrossAccept
	if a.ShardID == n.shardID && n.id != a.ReplicaID && !n.isSilent() {
		msg := n.makeCrossAcceptLocked(e, a.LocalSeq)
		own = &msg
	}
	n.mu.Unlock()
	if own != nil { n.broadcastTargets(MsgTypeCrossAccept, *own, own.TargetShards) }
	n.signalExecutor()
}

func (n *Node) applySuperAcceptLocked(e *crossEntry, a CrossSuperAccept) {
	idx := targetIndex(e.proposal.TargetShards, a.ShardID)
	if idx < 0 { return }
	if n.shardID == a.ShardID && a.RetireSeq > n.lastExecSeq {
		n.retiredSlots[a.RetireSeq] = true
		if old := n.crossBySeq[a.RetireSeq]; old != nil && old.proposal.Digest == a.RetireDigest {
			if old.retiredLocal[n.shardID] == nil { old.retiredLocal[n.shardID] = make(map[uint64]bool) }
			old.retiredLocal[n.shardID][a.RetireSeq] = true
			old.started, old.waiting, old.acceptedAll = false, true, false
			old.seqKnown[n.shardID] = false
			old.seqVector[targetIndex(old.proposal.TargetShards, n.shardID)] = 0
			delete(old.accepts, n.shardID)
			delete(old.commits, n.shardID)
		}
		delete(n.crossBySeq, a.RetireSeq)
	}
	if n.shardID == a.ShardID && a.LocalSeq >= n.nextSeq { n.nextSeq = a.LocalSeq + 1 }
	if previous := e.seqVector[idx]; previous > 0 && previous != a.LocalSeq { delete(n.crossBySeq, previous) }
	e.seqVector[idx] = a.LocalSeq
	e.seqKnown[a.ShardID] = true
	if a.ShardID == n.shardID {
		e.started, e.waiting = true, false
		delete(n.pendingReqs, reqKey(e.proposal.Request.ClientID, e.proposal.Request.ReqID))
		n.crossBySeq[a.LocalSeq] = e
	}
	e.lastProgress = time.Now()
}

func (n *Node) emitCrossAcceptLocked(e *crossEntry, seq uint64) {
	msg := n.makeCrossAcceptLocked(e, seq)
	n.broadcastTargets(MsgTypeCrossAccept, msg, e.proposal.TargetShards)
}

func (n *Node) makeCrossAcceptLocked(e *crossEntry, seq uint64) CrossAccept {
	a := CrossAccept{View: n.view, InitiatorShard: e.proposal.InitiatorShard,
		InitiatorSeq: e.proposal.InitiatorSeq, ShardID: n.shardID, LocalSeq: seq,
		TargetShards: append([]int(nil), e.proposal.TargetShards...), Digest: e.proposal.Digest, ReplicaID: n.id}
	a.Signature = crypto.Sign(n.keyPair.PrivateKey, a.SigningBytes())
	if e.accepts[n.shardID] == nil { e.accepts[n.shardID] = make(map[int]CrossAccept) }
	e.accepts[n.shardID][n.id] = a
	return a
}

func (n *Node) handleCrossAccept(a CrossAccept) {
	if !n.replicaInShard(a.ReplicaID, a.ShardID) || !n.verifyPeerSig(a.ReplicaID, a.SigningBytes(), a.Signature) { return }
	key := crossKeyFromFields(a.InitiatorShard, a.InitiatorSeq, a.Digest)
	n.mu.Lock()
	e := n.findCrossEntryLocked(a.InitiatorShard, a.InitiatorSeq, a.Digest)
	if e == nil { n.pendingAccepts[key] = append(n.pendingAccepts[key], a); n.mu.Unlock(); return }
	if !equalInts(a.TargetShards, e.proposal.TargetShards) || !containsInt(a.TargetShards, a.ShardID) { n.mu.Unlock(); return }
	if e.retiredLocal[a.ShardID] != nil && e.retiredLocal[a.ShardID][a.LocalSeq] { n.mu.Unlock(); return }
	idx := targetIndex(e.proposal.TargetShards, a.ShardID)
	if n.cfg.PrimaryGlobalID(a.ShardID, a.View) == a.ReplicaID {
		if e.seqKnown[a.ShardID] && e.seqVector[idx] != a.LocalSeq { n.mu.Unlock(); return }
		e.seqVector[idx], e.seqKnown[a.ShardID] = a.LocalSeq, true
		if a.ShardID == n.shardID { n.crossBySeq[a.LocalSeq] = e; if a.LocalSeq >= n.nextSeq { n.nextSeq = a.LocalSeq + 1 } }
	} else if !e.seqKnown[a.ShardID] || e.seqVector[idx] != a.LocalSeq {
		n.mu.Unlock(); return
	}
	if e.accepts[a.ShardID] == nil { e.accepts[a.ShardID] = make(map[int]CrossAccept) }
	e.accepts[a.ShardID][a.ReplicaID] = a
	e.lastProgress = time.Now()
	commit := n.maybeAcceptCrossLocked(e)
	n.mu.Unlock()
	if commit != nil { n.broadcastTargets(MsgTypeCrossCommit, *commit, e.proposal.TargetShards) }
}

func (n *Node) maybeAcceptCrossLocked(e *crossEntry) *CrossCommit {
	if e.acceptedAll { return nil }
	for _, shard := range e.proposal.TargetShards {
		if !e.seqKnown[shard] || len(e.accepts[shard]) < n.cfg.CommitQuorum() { return nil }
		seq := e.seqVector[targetIndex(e.proposal.TargetShards, shard)]
		count := 0
		for _, vote := range e.accepts[shard] { if vote.LocalSeq == seq { count++ } }
		if count < n.cfg.CommitQuorum() { return nil }
	}
	e.acceptedAll = true
	c := CrossCommit{View: n.view, InitiatorShard: e.proposal.InitiatorShard,
		InitiatorSeq: e.proposal.InitiatorSeq, TargetShards: append([]int(nil), e.proposal.TargetShards...),
		SeqVector: append([]uint64(nil), e.seqVector...), Digest: e.proposal.Digest, ReplicaID: n.id}
	c.Signature = crypto.Sign(n.keyPair.PrivateKey, c.SigningBytes())
	if e.commits[n.shardID] == nil { e.commits[n.shardID] = make(map[int]CrossCommit) }
	e.commits[n.shardID][n.id] = c
	return &c
}

func (n *Node) handleCrossCommit(c CrossCommit) {
	if !n.replicaInTargets(c.ReplicaID, c.TargetShards) || !n.verifyPeerSig(c.ReplicaID, c.SigningBytes(), c.Signature) { return }
	n.mu.Lock()
	e := n.findCrossEntryLocked(c.InitiatorShard, c.InitiatorSeq, c.Digest)
	if e == nil || !equalInts(c.TargetShards, e.proposal.TargetShards) || !equalUints(c.SeqVector, e.seqVector) { n.mu.Unlock(); return }
	shard := n.cfg.GetReplicaMust(c.ReplicaID).ShardID
	if e.commits[shard] == nil { e.commits[shard] = make(map[int]CrossCommit) }
	e.commits[shard][c.ReplicaID] = c
	if !e.committed && n.crossCommitQuorumLocked(e) {
		e.committed = true
		if localSeq := seqForShard(e, n.shardID); localSeq > 0 { n.crossBySeq[localSeq] = e }
	}
	committed := e.committed
	e.lastProgress = time.Now()
	n.mu.Unlock()
	if committed { n.signalExecutor() }
}

func (n *Node) crossCommitQuorumLocked(e *crossEntry) bool {
	for _, shard := range e.proposal.TargetShards {
		votes := e.commits[shard]
		if len(votes) < n.cfg.CommitQuorum() { return false }
		count := 0
		for _, vote := range votes { if equalUints(vote.SeqVector, e.seqVector) { count++ } }
		if count < n.cfg.CommitQuorum() { return false }
	}
	return true
}

func (n *Node) handleAcceptQuery(q AcceptQuery) {
	if _, ok := n.cfg.GetReplica(q.ReplicaID); !ok || !n.verifyPeerSig(q.ReplicaID, q.SigningBytes(), q.Signature) { return }
	n.mu.Lock(); e := n.findCrossEntryLocked(q.InitiatorShard, q.InitiatorSeq, q.Digest)
	var votes []CrossAccept
	if e != nil { for _, a := range e.accepts[n.shardID] { votes = append(votes, a) } }
	n.mu.Unlock()
	for _, vote := range votes { n.sendToPeer(q.ReplicaID, MsgTypeCrossAccept, vote, ScopeCrossShard) }
}

func (n *Node) handleCommitQuery(q CommitQuery) {
	if !n.verifyPeerSig(q.ReplicaID, q.SigningBytes(), q.Signature) { return }
	n.mu.Lock(); e := n.findCrossEntryLocked(q.InitiatorShard, q.InitiatorSeq, q.Digest)
	var votes []CrossCommit
	if e != nil { for _, byReplica := range e.commits { for _, vote := range byReplica { votes = append(votes, vote) } } }
	n.mu.Unlock()
	for _, vote := range votes { n.sendToPeer(q.ReplicaID, MsgTypeCrossCommit, vote, ScopeCrossShard) }
}

func (n *Node) findCrossEntryLocked(initiatorShard int, initiatorSeq uint64, digest string) *crossEntry {
	for _, e := range n.crossByReq {
		if e.proposal.InitiatorShard == initiatorShard && e.proposal.InitiatorSeq == initiatorSeq && e.proposal.Digest == digest { return e }
	}
	return nil
}

func (n *Node) execLoop() {
	for {
		select {
		case <-n.stopCh: return
		case <-n.execWake: n.drainExecutable()
		}
	}
}

func (n *Node) signalExecutor() {
	select { case n.execWake <- struct{}{}: default: }
}

func (n *Node) drainExecutable() {
	n.execMu.Lock()
	defer n.execMu.Unlock()
	for {
		n.mu.Lock()
		seq := n.lastExecSeq + 1
		if n.retiredSlots[seq] {
			delete(n.retiredSlots, seq)
			view := n.view
			n.lastExecSeq = seq
			if n.nextSeq <= seq { n.nextSeq = seq + 1 }
			n.mu.Unlock()
			entry := &app.TxLogEntry{Seq: seq, View: view, ShardID: n.shardID,
				TargetShards: []int{n.shardID}, SeqVector: []uint64{seq}, ClientID: "sharper-system",
				ReqID: fmt.Sprintf("noop-%d-%d", n.shardID, seq), TxHash: crypto.HashBytes([]byte(fmt.Sprintf("NOOP|%d|%d", n.shardID, seq))),
				Method: "NOOP", Path: "/noop", StatusCode: 200, Timestamp: time.Unix(int64(seq), 0).UTC()}
			if err := n.sm.Store().SaveSessionAndTxLog(nil, entry); err != nil { log.Printf("[node %d] persist NOOP at %d: %v", n.id, seq, err) }
			continue
		}
		var req ClientRequest
		var view, commonSeq uint64
		var vector []uint64
		var cross *crossEntry
		if e := n.intraBySeq[seq]; e != nil && e.committed && !e.executed {
			e.executed = true
			req, view, commonSeq = e.request, e.view, e.seq
			vector = []uint64{seq}
		} else if e := n.crossBySeq[seq]; e != nil && e.committed && !e.executed {
			e.executed = true
			cross = e
			req, view, commonSeq = e.proposal.Request, e.proposal.View, e.proposal.InitiatorSeq
			vector = append([]uint64(nil), e.seqVector...)
		} else {
			n.mu.Unlock()
			return
		}
		if req.MuxID == "" { req.MuxID = "" }
		n.lastExecSeq = seq
		if n.nextSeq <= seq { n.nextSeq = seq + 1 }
		n.mu.Unlock()

		ctx := app.ExecutionContext{View: view, Seq: commonSeq, LogSeq: seq, ShardID: n.shardID,
			TargetShards: append([]int(nil), req.TargetShards...), SeqVector: append([]uint64(nil), vector...),
			ClientID: req.ClientID, ReqID: req.ReqID, TimestampUnixNano: req.TimestampUnixNano}
		response := n.sm.Execute(ctx, req.Operation)
		reply := Reply{View: view, Seq: commonSeq, ShardID: n.shardID, TargetShards: append([]int(nil), req.TargetShards...), ClientID: req.ClientID,
			MuxID: req.MuxID, ReqID: req.ReqID, ReplicaID: n.id, Response: response}
		reply.ResultDigest = ComputeResultDigest(response)
		reply.Signature = crypto.Sign(n.keyPair.PrivateKey, reply.SigningBytes())
		if n.fault.Load().(FaultBehavior) == FaultCorruptReply { reply.ResultDigest = crypto.HashBytes([]byte("corrupt:" + reply.ResultDigest)) }
		key := reqKey(req.ClientID, req.ReqID)
		n.mu.Lock()
		n.dedup[key] = reply
		delete(n.pendingReqs, key)
		if cross != nil { cross.lastProgress = time.Now() }
		toStart := n.bufferedCrossStartsLocked()
		n.mu.Unlock()
		n.sendReplyToClient(reply)
		for _, proposal := range toStart { n.reproposeBuffered(proposal) }
	}
}

func (n *Node) bufferedCrossStartsLocked() []CrossPropose {
	if n.cfg.PrimaryGlobalID(n.shardID, n.view) != n.id { return nil }
	entries := make([]*crossEntry, 0)
	for _, e := range n.crossByReq { if e.waiting && !e.committed && !e.acceptedAll { entries = append(entries, e) } }
	sort.Slice(entries, func(i, j int) bool { return compareCrossPriority(entries[i].proposal, entries[j].proposal) < 0 })
	var result []CrossPropose
	for _, e := range entries {
		blocked := false
		for _, active := range n.crossByReq {
			if active != e && active.started && !active.committed && overlapsCross(e.proposal.TargetShards, active.proposal.TargetShards) { blocked = true; break }
		}
		if blocked { continue }
		if e.proposal.InitiatorShard == n.shardID {
			result = append(result, e.proposal)
		} else {
			// A remote initiator will send a fresh proposal after its own queued slot retires.
			e.waiting = true
		}
	}
	return result
}

func (n *Node) reproposeBuffered(old CrossPropose) {
	n.mu.Lock()
	if n.cfg.PrimaryGlobalID(n.shardID, n.view) != n.id || old.InitiatorShard != n.shardID { n.mu.Unlock(); return }
	key := reqKey(old.Request.ClientID, old.Request.ReqID)
	e := n.crossByReq[key]
	if e == nil || !e.waiting || e.committed { n.mu.Unlock(); return }
	seq := n.nextSeq
	n.nextSeq++
	p := old
	p.View, p.InitiatorSeq, p.ReplicaID = n.view, seq, n.id
	p.Signature = crypto.Sign(n.keyPair.PrivateKey, p.SigningBytes())
	e.proposal = p
	e.seqVector = make([]uint64, len(p.TargetShards))
	e.seqKnown = make(map[int]bool)
	e.accepts = make(map[int]map[int]CrossAccept)
	e.commits = make(map[int]map[int]CrossCommit)
	e.started, e.waiting, e.acceptedAll = false, false, false
	e.committed, e.executed = false, false
	e.conflictSince = time.Time{}
	e.seqVector[targetIndex(p.TargetShards, n.shardID)] = seq
	e.seqKnown[n.shardID] = true
	e.lastProgress = time.Now()
	n.seqByReq[key] = seq
	if n.cfg.ConflictMode == "super" { n.broadcastTargets(MsgTypeCrossSuperPropose, CrossSuperPropose{CrossPropose: p}, p.TargetShards) } else { n.broadcastTargets(MsgTypeCrossPropose, p, p.TargetShards) }
	n.startCrossLocalLocked(e, seq)
	n.mu.Unlock()
}

func (n *Node) sendReplyToClient(reply Reply) {
	if n.isSilent() || reply.MuxID == "" { return }
	raw, err := json.Marshal(reply)
	if err != nil { return }
	n.mu.Lock(); conn := n.clientConns[reply.MuxID]; n.mu.Unlock()
	scope := ScopeIntraShard
	msgType := MsgTypeReply
	if len(reply.TargetShards) > 1 { scope, msgType = ScopeCrossShard, MsgTypeCrossReply }
	if conn != nil { conn.Send(transport.Envelope{Type: msgType, Scope: scope, Payload: raw}) }
}

func (n *Node) watchdogLoop() {
	interval := time.Duration(n.cfg.ViewChangeTimeoutMs/4) * time.Millisecond
	if interval < 100*time.Millisecond { interval = 100*time.Millisecond }
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-n.stopCh: return
		case now := <-ticker.C:
			n.mu.Lock()
			n.resolveDeadlocksLocked(now)
			var trigger uint64
			for _, at := range n.pendingReqs {
				if now.Sub(at) >= time.Duration(n.cfg.ViewChangeTimeoutMs)*time.Millisecond { trigger = n.view + 1; break }
			}
			stale := make([]CrossPropose, 0)
			for _, e := range n.crossByReq {
				if e.started && !e.committed && now.Sub(e.lastProgress) >= time.Duration(n.cfg.ViewChangeTimeoutMs)*time.Millisecond { stale = append(stale, e.proposal) }
			}
			n.mu.Unlock()
			for _, p := range stale {
				for _, shard := range p.TargetShards {
					q := FailureQuery{ShardID: shard, NewView: n.currentView() + 1, ReplicaID: n.id}
					q.Signature = crypto.Sign(n.keyPair.PrivateKey, q.SigningBytes())
					raw, _ := json.Marshal(q)
					for _, replica := range n.cfg.ReplicasInShard(shard) {
						if replica.ID != n.id { n.peerMesh.Send(replica.ID, transport.Envelope{Type: MsgTypeFailureQuery, Scope: ScopeCrossShard, Payload: raw}) }
					}
				}
				q := AcceptQuery{InitiatorShard: p.InitiatorShard, InitiatorSeq: p.InitiatorSeq, Digest: p.Digest, ReplicaID: n.id}
				q.Signature = crypto.Sign(n.keyPair.PrivateKey, q.SigningBytes())
				n.broadcastTargets(MsgTypeAcceptQuery, q, p.TargetShards)
				cq := CommitQuery{InitiatorShard: p.InitiatorShard, InitiatorSeq: p.InitiatorSeq, Digest: p.Digest, ReplicaID: n.id}
				cq.Signature = crypto.Sign(n.keyPair.PrivateKey, cq.SigningBytes())
				n.broadcastTargets(MsgTypeCommitQuery, cq, p.TargetShards)
			}
			if trigger > 0 { n.triggerViewChange(trigger) }
		}
	}
}

func (n *Node) resolveDeadlocksLocked(now time.Time) {
	if n.cfg.PrimaryGlobalID(n.shardID, n.view) != n.id { return }
	delay := time.Duration(n.cfg.ConflictTimeoutMs) * time.Millisecond
	for _, high := range n.crossByReq {
		if !high.waiting || high.conflictSince.IsZero() || now.Sub(high.conflictSince) < delay || high.committed { continue }
		for _, low := range n.crossByReq {
			if low == high || !low.started || low.committed || low.acceptedAll || !overlapsCross(high.proposal.TargetShards, low.proposal.TargetShards) { continue }
			if compareCrossPriority(high.proposal, low.proposal) >= 0 { continue }
			retireSeq := seqForShard(low, n.shardID)
			if retireSeq > n.lastExecSeq { n.retiredSlots[retireSeq] = true }
			if low.retiredLocal[n.shardID] == nil { low.retiredLocal[n.shardID] = make(map[uint64]bool) }
			low.retiredLocal[n.shardID][retireSeq] = true
			delete(n.crossBySeq, retireSeq)
			low.started, low.waiting, low.acceptedAll = false, true, false
			low.seqKnown[n.shardID] = false
			idx := targetIndex(low.proposal.TargetShards, n.shardID)
			if idx >= 0 { low.seqVector[idx] = 0 }
			delete(low.accepts, n.shardID)
			delete(low.commits, n.shardID)
			high.retireDigest, high.retireSeq = low.proposal.Digest, retireSeq
			high.waiting, high.conflictSince = false, time.Time{}
			n.startCrossLocalLocked(high, 0)
			n.signalExecutor()
			break
		}
	}
}

func (n *Node) triggerViewChange(newView uint64) {
	n.mu.Lock()
	if newView <= n.view { newView = n.view + 1 }
	if n.viewChanges[newView] == nil { n.viewChanges[newView] = make(map[int]ViewChange) }
	n.inViewChange = true
	vc := ViewChange{ShardID: n.shardID, NewView: newView, ReplicaID: n.id}
	vc.Signature = crypto.Sign(n.keyPair.PrivateKey, vc.SigningBytes())
	n.viewChanges[newView][n.id] = vc
	n.pendingReqs = make(map[string]time.Time)
	np := n.maybeConstructNewPrimaryLocked(newView)
	n.mu.Unlock()
	n.broadcastShard(MsgTypeViewChange, vc, n.shardID)
	if np != nil { n.broadcastShard(MsgTypeNewPrimary, *np, n.shardID); n.handleNewPrimary(*np) }
}

func (n *Node) handleViewChange(vc ViewChange) {
	if vc.ShardID != n.shardID || !n.replicaInShard(vc.ReplicaID, n.shardID) || !n.verifyPeerSig(vc.ReplicaID, vc.SigningBytes(), vc.Signature) { return }
	n.mu.Lock()
	if vc.NewView <= n.view { n.mu.Unlock(); return }
	if n.viewChanges[vc.NewView] == nil { n.viewChanges[vc.NewView] = make(map[int]ViewChange) }
	n.viewChanges[vc.NewView][vc.ReplicaID] = vc
	needJoin := !n.inViewChange && len(n.viewChanges[vc.NewView]) >= n.cfg.FPerShard+1
	np := n.maybeConstructNewPrimaryLocked(vc.NewView)
	n.mu.Unlock()
	if needJoin { n.triggerViewChange(vc.NewView); return }
	if np != nil { n.broadcastShard(MsgTypeNewPrimary, *np, n.shardID); n.handleNewPrimary(*np) }
}

func (n *Node) maybeConstructNewPrimaryLocked(view uint64) *NewPrimary {
	primary := n.cfg.PrimaryGlobalID(n.shardID, view)
	votes := n.viewChanges[view]
	if n.id != primary || len(votes) < n.cfg.CommitQuorum() { return nil }
	certs := make([]ViewChange, 0, len(votes))
	for _, vote := range votes { certs = append(certs, vote) }
	sort.Slice(certs, func(i, j int) bool { return certs[i].ReplicaID < certs[j].ReplicaID })
	np := &NewPrimary{ShardID: n.shardID, View: view, ReplicaID: n.id, NextSeq: n.nextSeq, Certificates: certs}
	np.Signature = crypto.Sign(n.keyPair.PrivateKey, np.SigningBytes())
	return np
}

func (n *Node) handleNewPrimary(np NewPrimary) {
	if np.ShardID != n.shardID || np.ReplicaID != n.cfg.PrimaryGlobalID(n.shardID, np.View) || !n.verifyPeerSig(np.ReplicaID, np.SigningBytes(), np.Signature) { return }
	seen := make(map[int]bool)
	for _, vc := range np.Certificates {
		if vc.ShardID != n.shardID || vc.NewView != np.View || seen[vc.ReplicaID] || !n.replicaInShard(vc.ReplicaID, n.shardID) || !n.verifyPeerSig(vc.ReplicaID, vc.SigningBytes(), vc.Signature) { return }
		seen[vc.ReplicaID] = true
	}
	if len(seen) < n.cfg.CommitQuorum() { return }
	n.mu.Lock()
	if np.View <= n.view && !n.inViewChange { n.mu.Unlock(); return }
	n.view, n.inViewChange = np.View, false
	viewNextSeq := np.NextSeq
	if n.nextSeq > viewNextSeq { viewNextSeq = n.nextSeq }
	for seq := n.lastExecSeq + 1; seq < viewNextSeq; seq++ {
		if e := n.intraBySeq[seq]; e != nil && (e.prepared || e.committed) { continue }
		if e := n.crossBySeq[seq]; e != nil && (e.acceptedAll || e.committed) { continue }
		n.retiredSlots[seq] = true
	}
	if viewNextSeq > n.nextSeq { n.nextSeq = viewNextSeq }
	for key, seq := range n.seqByReq {
		if entry := n.intraBySeq[seq]; entry != nil && entry.committed { continue }
		if entry := n.crossBySeq[seq]; entry != nil && (entry.acceptedAll || entry.committed) { continue }
		delete(n.seqByReq, key)
	}
	for key := range n.pendingReqs { n.pendingReqs[key] = time.Now() }
	var rePropose []CrossPropose
	if n.cfg.PrimaryGlobalID(n.shardID, n.view) == n.id {
		for _, e := range n.crossByReq {
			if e.proposal.InitiatorShard == n.shardID && !e.committed && !e.acceptedAll && !e.executed {
				e.waiting = true
				rePropose = append(rePropose, e.proposal)
			} else if containsInt(e.proposal.TargetShards, n.shardID) && !e.committed && !e.acceptedAll && !e.executed {
				e.started, e.waiting = false, false
				seq := seqForShard(e, n.shardID)
				if seq <= n.lastExecSeq { seq = 0 }
				n.startCrossLocalLocked(e, seq)
			}
		}
	}
	n.mu.Unlock()
	n.signalExecutor()
	for _, p := range rePropose { n.reproposeBuffered(p) }
}

func (n *Node) currentView() uint64 { n.mu.Lock(); defer n.mu.Unlock(); return n.view }

func (n *Node) verifyPeerSig(id int, payload, signature []byte) bool {
	pub, ok := n.peerPubs[id]
	return ok && crypto.Verify(pub, payload, signature)
}

func (n *Node) replicaInShard(id, shard int) bool {
	r, ok := n.cfg.GetReplica(id)
	return ok && r.ShardID == shard
}

func (n *Node) replicaInTargets(id int, targets []int) bool {
	r, ok := n.cfg.GetReplica(id)
	return ok && containsInt(targets, r.ShardID)
}

func (n *Node) normalizeTargets(targets []int) ([]int, error) {
	if len(targets) == 0 { return nil, fmt.Errorf("target_shards must not be empty") }
	copyTargets := append([]int(nil), targets...)
	sort.Ints(copyTargets)
	for i, shard := range copyTargets {
		if shard < 0 || shard >= n.cfg.NumShards { return nil, fmt.Errorf("target shard %d out of range", shard) }
		if i > 0 && copyTargets[i-1] == shard { return nil, fmt.Errorf("duplicate target shard %d", shard) }
	}
	return copyTargets, nil
}

func targetIndex(targets []int, shard int) int {
	for i, target := range targets { if target == shard { return i } }
	return -1
}
func containsInt(values []int, value int) bool { return targetIndex(values, value) >= 0 }
func equalInts(a, b []int) bool {
	if len(a) != len(b) { return false }
	for i := range a { if a[i] != b[i] { return false } }
	return true
}
func equalUints(a, b []uint64) bool {
	if len(a) != len(b) { return false }
	for i := range a { if a[i] != b[i] { return false } }
	return true
}
func overlapsCross(a, b []int) bool {
	count := 0
	for _, shard := range a { if containsInt(b, shard) { count++ } }
	return count > 1
}
func compareCrossPriority(a, b CrossPropose) int {
	if a.InitiatorShard < b.InitiatorShard { return -1 }; if a.InitiatorShard > b.InitiatorShard { return 1 }
	if a.InitiatorSeq < b.InitiatorSeq { return -1 }; if a.InitiatorSeq > b.InitiatorSeq { return 1 }
	return strings.Compare(a.Digest, b.Digest)
}
func seqForShard(e *crossEntry, shard int) uint64 {
	idx := targetIndex(e.proposal.TargetShards, shard)
	if idx < 0 || idx >= len(e.seqVector) { return 0 }
	return e.seqVector[idx]
}
func crossKeyFromFields(shard int, seq uint64, digest string) string { return fmt.Sprintf("%d|%d|%s", shard, seq, digest) }

func (n *Node) broadcastShard(msgType string, payload interface{}, shard int) {
	for _, peer := range n.cfg.ReplicasInShard(shard) { if peer.ID != n.id { n.sendToPeer(peer.ID, msgType, payload, ScopeIntraShard) } }
}
func (n *Node) broadcastTargets(msgType string, payload interface{}, shards []int) {
	for _, shard := range shards { for _, peer := range n.cfg.ReplicasInShard(shard) { if peer.ID != n.id { n.sendToPeer(peer.ID, msgType, payload, ScopeCrossShard) } } }
}
func (n *Node) sendToPeer(id int, msgType string, payload interface{}, scope string) {
	if n.isSilent() { return }
	raw, err := json.Marshal(payload)
	if err != nil { return }
	n.peerMesh.Send(id, transport.Envelope{Type: msgType, Scope: scope, Payload: raw})
}



