package client

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/protocol"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/transport"
)

// Client multiplexes signed requests over persistent TCP connections to all replicas.
type Client struct {
	cfg         *config.ClusterConfig
	muxID       string
	replicaPubs map[int]ed25519.PublicKey
	connsMu     sync.RWMutex
	conns       map[int]*replicaConn
	pendingMu   sync.Mutex
	pending     map[string]*replyCollector
	views       []atomic.Uint64
	reqCounter  atomic.Uint64
	stopCh      chan struct{}
	stopOnce    sync.Once
}

type replicaConn struct {
	id    int
	addr  string
	muxID string
	conn  *transport.Conn
	raw   net.Conn
}

type replyCollector struct {
	clientID string
	reqID    string
	targets  []int
	mu       sync.Mutex
	byShard  map[int]map[string]map[int]protocol.Reply
	done     bool
	doneCh   chan protocol.Reply
}

func NewClient(cfg *config.ClusterConfig, muxID string) (*Client, error) {
	if err := cfg.Validate(); err != nil { return nil, err }
	if muxID == "" { muxID = fmt.Sprintf("mux-%d", time.Now().UnixNano()) }
	c := &Client{cfg: cfg, muxID: muxID, replicaPubs: make(map[int]ed25519.PublicKey),
		conns: make(map[int]*replicaConn), pending: make(map[string]*replyCollector),
		views: make([]atomic.Uint64, cfg.NumShards), stopCh: make(chan struct{})}
	for _, r := range cfg.Replicas {
		var pub ed25519.PublicKey
		if r.PublicKey != "" {
			var err error
			pub, err = crypto.DecodePublicKey(r.PublicKey)
			if err != nil { return nil, fmt.Errorf("replica %d public key: %w", r.ID, err) }
		} else {
			kp, err := crypto.DeriveReplicaKeyPair(cfg.ClusterName, r.ID)
			if err != nil { return nil, err }
			pub = kp.PublicKey
		}
		c.replicaPubs[r.ID] = pub
		rc := &replicaConn{id: r.ID, addr: r.ClientAddr(), muxID: muxID}
		c.conns[r.ID] = rc
		go c.maintainReplicaConn(rc)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.hasShardQuorums() { break }
		time.Sleep(25 * time.Millisecond)
	}
	return c, nil
}

func (c *Client) ConnectedReplicas() int {
	c.connsMu.RLock(); defer c.connsMu.RUnlock()
	count := 0
	for _, rc := range c.conns { if rc.conn != nil { count++ } }
	return count
}

func (c *Client) hasShardQuorums() bool {
	c.connsMu.RLock(); defer c.connsMu.RUnlock()
	for shard := 0; shard < c.cfg.NumShards; shard++ {
		count := 0
		for _, r := range c.cfg.ReplicasInShard(shard) { if rc := c.conns[r.ID]; rc != nil && rc.conn != nil { count++ } }
		if count < c.cfg.ReplyQuorum(shard) { return false }
	}
	return true
}

func (c *Client) Close() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		c.connsMu.Lock()
		for _, rc := range c.conns { if rc.conn != nil { _ = rc.conn.Close() } }
		c.connsMu.Unlock()
	})
}

func (c *Client) NextReqID(prefix string) string {
	if prefix == "" { prefix = "req" }
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), c.reqCounter.Add(1))
}

// Execute submits one transaction and waits for f_j+1 matching signed replies
// from every involved shard. Its latency is t_res-t_req.
func (c *Client) Execute(ctx context.Context, clientID, reqID string, targetShards []int, op app.AppRequest) (app.AppResponse, time.Duration, error) {
	if clientID == "" { clientID = "sharper-client" }
	if reqID == "" { reqID = c.NextReqID(clientID) }
	if len(targetShards) == 0 { return app.AppResponse{}, 0, fmt.Errorf("targetShards must include at least one shard") }
	initiatorShard := targetShards[0]
	targets, err := c.normalizeTargets(targetShards)
	if err != nil { return app.AppResponse{}, 0, err }
	if !contains(targets, initiatorShard) { return app.AppResponse{}, 0, fmt.Errorf("initiator shard %d is not in targetShards", initiatorShard) }
	collector := &replyCollector{clientID: clientID, reqID: reqID, targets: targets,
		byShard: make(map[int]map[string]map[int]protocol.Reply), doneCh: make(chan protocol.Reply, 1)}
	key := requestKey(clientID, reqID)
	c.pendingMu.Lock()
	if _, exists := c.pending[key]; exists { c.pendingMu.Unlock(); return app.AppResponse{}, 0, fmt.Errorf("request %s is already pending", reqID) }
	c.pending[key] = collector
	c.pendingMu.Unlock()
	defer func() { c.pendingMu.Lock(); delete(c.pending, key); c.pendingMu.Unlock() }()

	tReq := time.Now()
	request := protocol.ClientRequest{ClientID: clientID, MuxID: c.muxID, ReqID: reqID,
		TimestampUnixNano: tReq.UnixNano(), InitiatorShard: initiatorShard, TargetShards: targets, Operation: op}
	clientKey, err := crypto.DeriveClientKeyPair(clientID)
	if err != nil { return app.AppResponse{}, 0, err }
	request.Signature = crypto.Sign(clientKey.PrivateKey, request.SigningBytes())
	payload, err := json.Marshal(request)
	if err != nil { return app.AppResponse{}, 0, fmt.Errorf("marshal request: %w", err) }
	scope := protocol.ScopeIntraShard
	if len(targets) > 1 { scope = protocol.ScopeCrossShard }
	env := transport.Envelope{Type: protocol.MsgTypeRequest, Scope: scope, Payload: payload}
	primary := c.cfg.PrimaryGlobalID(initiatorShard, c.views[initiatorShard].Load())
	if !c.sendToReplica(primary, env) { c.broadcastToTargets([]int{initiatorShard}, env) }

	retry := time.NewTicker(250 * time.Millisecond)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return app.AppResponse{}, time.Since(tReq), fmt.Errorf("SharPer quorum timeout for %s: %w", reqID, ctx.Err())
		case reply := <-collector.doneCh:
			latency := time.Since(tReq)
			c.updateView(initiatorShard, reply.View)
			return reply.Response, latency, nil
		case <-retry.C:
			// Keep client retries within the initiator shard. Its replicas share
			// one view number and the initiator primary coordinates remote shards.
			c.broadcastToTargets([]int{initiatorShard}, env)
		}
	}
}

func (c *Client) normalizeTargets(targets []int) ([]int, error) {
	if len(targets) == 0 { return nil, fmt.Errorf("targetShards must include at least one shard") }
	copyTargets := append([]int(nil), targets...)
	sort.Ints(copyTargets)
	for i, shard := range copyTargets {
		if shard < 0 || shard >= c.cfg.NumShards { return nil, fmt.Errorf("target shard %d out of range", shard) }
		if i > 0 && copyTargets[i-1] == shard { return nil, fmt.Errorf("duplicate target shard %d", shard) }
	}
	return copyTargets, nil
}

func (c *Client) sendToReplica(id int, env transport.Envelope) bool {
	c.connsMu.RLock(); rc := c.conns[id]; var conn *transport.Conn
	if rc != nil { conn = rc.conn }
	c.connsMu.RUnlock()
	return conn != nil && conn.Send(env)
}

func (c *Client) broadcastToTargets(targets []int, env transport.Envelope) {
	c.connsMu.RLock()
	var conns []*transport.Conn
	for _, shard := range targets { for _, r := range c.cfg.ReplicasInShard(shard) { if rc := c.conns[r.ID]; rc != nil && rc.conn != nil { conns = append(conns, rc.conn) } } }
	c.connsMu.RUnlock()
	for _, conn := range conns { conn.Send(env) }
}

func (c *Client) updateView(shard int, view uint64) {
	if shard < 0 || shard >= len(c.views) { return }
	for { old := c.views[shard].Load(); if view <= old || c.views[shard].CompareAndSwap(old, view) { return } }
}

func (c *Client) maintainReplicaConn(rc *replicaConn) {
	for {
		select { case <-c.stopCh: return; default: }
		raw, err := net.DialTimeout("tcp", rc.addr, time.Second)
		if err != nil { select { case <-c.stopCh: return; case <-time.After(150*time.Millisecond): continue } }
		if tcp, ok := raw.(*net.TCPConn); ok { _ = tcp.SetNoDelay(true); _ = tcp.SetKeepAlive(true); _ = tcp.SetKeepAlivePeriod(15*time.Second) }
		conn := transport.NewConn(raw, nil)
		hello, _ := json.Marshal(protocol.ClientHello{MuxID: rc.muxID})
		conn.Send(transport.Envelope{Type: protocol.MsgTypeClientHello, Payload: hello})
		c.connsMu.Lock(); rc.raw, rc.conn = raw, conn; c.connsMu.Unlock()
		c.readReplicaReplies(rc.id, raw)
		c.connsMu.Lock(); if rc.conn == conn { rc.conn, rc.raw = nil, nil }; c.connsMu.Unlock()
		_ = conn.Close()
		select { case <-c.stopCh: return; case <-time.After(150*time.Millisecond): }
	}
}

func (c *Client) readReplicaReplies(replicaID int, raw net.Conn) {
	br := bufio.NewReaderSize(raw, 64*1024)
	for {
		env, err := transport.ReadEnvelope(br, nil)
		if err != nil { return }
		if env.Type != protocol.MsgTypeReply && env.Type != protocol.MsgTypeCrossReply { continue }
		var reply protocol.Reply
		if json.Unmarshal(env.Payload, &reply) != nil || reply.ReplicaID != replicaID { continue }
		c.handleReply(reply)
	}
}

func (c *Client) handleReply(reply protocol.Reply) {
	pub, ok := c.replicaPubs[reply.ReplicaID]
	if !ok || !crypto.Verify(pub, reply.SigningBytes(), reply.Signature) || protocol.ComputeResultDigest(reply.Response) != reply.ResultDigest { return }
	r, ok := c.cfg.GetReplica(reply.ReplicaID)
	if !ok || r.ShardID != reply.ShardID || !contains(reply.TargetShards, reply.ShardID) { return }
	c.pendingMu.Lock(); collector := c.pending[requestKey(reply.ClientID, reply.ReqID)]; c.pendingMu.Unlock()
	if collector == nil || reply.MuxID != c.muxID || !equalTargets(collector.targets, reply.TargetShards) { return }
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if collector.done { return }
	if collector.byShard[reply.ShardID] == nil { collector.byShard[reply.ShardID] = make(map[string]map[int]protocol.Reply) }
	group := fmt.Sprintf("%d|%s", reply.Response.StatusCode, reply.ResultDigest)
	if collector.byShard[reply.ShardID][group] == nil { collector.byShard[reply.ShardID][group] = make(map[int]protocol.Reply) }
	collector.byShard[reply.ShardID][group][reply.ReplicaID] = reply
	quorum := c.cfg.ReplyQuorum(reply.ShardID)
	if len(collector.byShard[reply.ShardID][group]) < quorum { return }
	for _, shard := range collector.targets {
		if len(collector.byShard[shard][group]) < c.cfg.ReplyQuorum(shard) { return }
	}
	collector.done = true
	select { case collector.doneCh <- reply: default: }
}

func requestKey(clientID, reqID string) string { return clientID + "\x00" + reqID }
func contains(values []int, target int) bool { for _, value := range values { if value == target { return true } }; return false }
func equalTargets(a, b []int) bool {
	if len(a) != len(b) { return false }
	for i := range a { if a[i] != b[i] { return false } }
	return true
}

// ExecuteWorkflow runs the six deterministic supply-chain operations on one
// shard or replicates every step to the two selected shards.
func (c *Client) ExecuteWorkflow(ctx context.Context, clientID, iterPrefix, packageID, signature string, targetShards []int) ([]StepResult, error) {
	if packageID == "" { packageID = "PKG-001" }
	if signature == "" { signature = "sig_acme_electronics_001" }
	steps := make([]StepResult, 0, 6)
	call := func(suffix, name string, method string, path string, body string) (app.AppResponse, error) {
		reqID := iterPrefix + "-" + suffix
		resp, latency, err := c.Execute(ctx, clientID, reqID, targetShards, app.AppRequest{Method: method, Path: path, Body: body})
		steps = append(steps, StepResult{ReqID: reqID, Step: name, Latency: latency, Success: err == nil && resp.StatusCode < 400})
		if err != nil { return resp, err }
		if resp.StatusCode >= 400 { return resp, fmt.Errorf("%s HTTP %d: %s", name, resp.StatusCode, resp.Body) }
		return resp, nil
	}
	resp, err := call("step1-start", "Start Session", "POST", "/session/start", `{"operator_id":"OPR-001"}`)
	if err != nil { return steps, fmt.Errorf("start session: %w", err) }
	var session struct { SessionID string `json:"session_id"` }
	if json.Unmarshal([]byte(resp.Body), &session) != nil || session.SessionID == "" { return steps, errors.New("start session: missing session_id") }

	path := "/session/" + session.SessionID
	if _, err = call("step2-scan", "Scan Package", "POST", path+"/scan", fmt.Sprintf(`{"package_id":%q}`, packageID)); err != nil { return steps, fmt.Errorf("scan package: %w", err) }
	if _, err = call("step3-validate", "Validate Package", "POST", path+"/validate", fmt.Sprintf(`{"package_id":%q,"signature":%q}`, packageID, signature)); err != nil { return steps, fmt.Errorf("validate package: %w", err) }
	if _, err = call("step4-qc", "Quality Check", "POST", path+"/qc", `{"passed":true,"issues":[]}`); err != nil { return steps, fmt.Errorf("quality check: %w", err) }
	if _, err = call("step5-label", "Label Package", "POST", path+"/label", `{"courier_id":"CUR-001"}`); err != nil { return steps, fmt.Errorf("label package: %w", err) }
	if _, err = call("step6-commit", "Commit Session", "POST", path+"/commit", `{}`); err != nil { return steps, fmt.Errorf("commit session: %w", err) }
	return steps, nil
}

type StepResult struct {
	ReqID   string
	Step    string
	Latency time.Duration
	Success bool
}

