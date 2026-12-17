package client

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/protocol"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/transport"
)

// Client manages persistent connections to all n PBFT replicas and confirms
// each operation only after collecting 2f+1 matching signed Reply messages.
type Client struct {
	cfg         *config.ClusterConfig
	muxID       string
	replicaPubs map[int]ed25519.PublicKey

	connsMu sync.RWMutex
	conns   map[int]*replicaConn

	pendingMu sync.Mutex
	pending   map[string]*replyCollector

	currentView atomic.Uint64
	reqCounter  atomic.Uint64
	stopCh      chan struct{}
	stopOnce    sync.Once
}

type replicaConn struct {
	id      int
	addr    string
	muxID   string
	conn    *transport.Conn
	raw     net.Conn
	done    chan struct{}
}

type replyCollector struct {
	reqID      string
	quorum     int
	mu         sync.Mutex
	byReplica  map[int]protocol.Reply
	byDigest   map[string]int
	doneCh     chan protocol.Reply
	completed  bool
}

// NewClient connects to all n replicas in cfg and registers muxID for receiving Reply messages.
func NewClient(cfg *config.ClusterConfig, muxID string) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if muxID == "" {
		muxID = fmt.Sprintf("mux-%d", time.Now().UnixNano())
	}

	replicaPubs := make(map[int]ed25519.PublicKey, cfg.N)
	for _, r := range cfg.Replicas {
		if r.PublicKey != "" {
			pub, err := crypto.DecodePublicKey(r.PublicKey)
			if err != nil {
				return nil, fmt.Errorf("decode replica %d pubkey: %w", r.ID, err)
			}
			replicaPubs[r.ID] = pub
		} else {
			replicaPubs[r.ID] = crypto.DeriveReplicaKeyPair(cfg.ClusterName, r.ID).PublicKey
		}
	}

	c := &Client{
		cfg:         cfg,
		muxID:       muxID,
		replicaPubs: replicaPubs,
		conns:       make(map[int]*replicaConn, cfg.N),
		pending:     make(map[string]*replyCollector),
		stopCh:      make(chan struct{}),
	}

	for _, r := range cfg.Replicas {
		rc := &replicaConn{
			id:    r.ID,
			addr:  r.ClientAddr(),
			muxID: muxID,
			done:  make(chan struct{}),
		}
		c.conns[r.ID] = rc
		go c.maintainReplicaConn(rc)
	}

	// Wait briefly for initial connections (at least 2f+1 replicas) to establish.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.ConnectedReplicas() >= cfg.ReplyQuorum() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	return c, nil
}

// ConnectedReplicas returns how many replicas currently have active client TCP connections.
func (c *Client) ConnectedReplicas() int {
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()
	count := 0
	for _, rc := range c.conns {
		if rc.conn != nil {
			count++
		}
	}
	return count
}

// Close closes all replica connections.
func (c *Client) Close() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		c.connsMu.Lock()
		for _, rc := range c.conns {
			if rc.conn != nil {
				_ = rc.conn.Close()
			}
		}
		c.connsMu.Unlock()
	})
}

// NextReqID generates a unique client request ID.
func (c *Client) NextReqID(prefix string) string {
	n := c.reqCounter.Add(1)
	if prefix == "" {
		prefix = "req"
	}
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), n)
}

// Execute sends op through full PBFT consensus and waits for 2f+1 matching replies.
// Returned latency is strictly L = t_res - t_req.
func (c *Client) Execute(ctx context.Context, clientID, reqID string, op app.AppRequest) (app.AppResponse, time.Duration, error) {
	if reqID == "" {
		reqID = c.NextReqID(clientID)
	}

	collector := &replyCollector{
		reqID:     reqID,
		quorum:    c.cfg.ReplyQuorum(),
		byReplica: make(map[int]protocol.Reply, c.cfg.N),
		byDigest:  make(map[string]int),
		doneCh:    make(chan protocol.Reply, 1),
	}

	c.pendingMu.Lock()
	c.pending[reqID] = collector
	c.pendingMu.Unlock()

	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, reqID)
		c.pendingMu.Unlock()
	}()

	tReq := time.Now()
	req := protocol.ClientRequest{
		ClientID:          clientID,
		MuxID:             c.muxID,
		ReqID:             reqID,
		TimestampUnixNano: tReq.UnixNano(),
		Operation:         op,
	}

	raw, err := json.Marshal(req)
	if err != nil {
		return app.AppResponse{}, 0, fmt.Errorf("marshal request: %w", err)
	}
	env := transport.Envelope{
		Type:    protocol.MsgTypeRequest,
		Payload: raw,
	}

	// Send initial request to current primary.
	primaryID := c.cfg.PrimaryForView(c.currentView.Load())
	if !c.sendToReplica(primaryID, env) {
		// If primary link is down, broadcast to all replicas to initiate recovery/view-change.
		c.broadcastToReplicas(env)
	}

	// Periodic retry/broadcast timer if primary is silent or stalled.
	retryInterval := time.Duration(c.cfg.ViewChangeTimeoutMs/2) * time.Millisecond
	if retryInterval < 500*time.Millisecond {
		retryInterval = 500 * time.Millisecond
	}
	retryTicker := time.NewTicker(retryInterval)
	defer retryTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return app.AppResponse{}, time.Since(tReq), fmt.Errorf("pbft quorum timeout (%s): %w", reqID, ctx.Err())
		case reply := <-collector.doneCh:
			latency := time.Since(tReq)
			c.updateView(reply.View)
			return reply.Response, latency, nil
		case <-retryTicker.C:
			c.broadcastToReplicas(env)
		}
	}
}

func (c *Client) updateView(view uint64) {
	for {
		cur := c.currentView.Load()
		if view <= cur {
			return
		}
		if c.currentView.CompareAndSwap(cur, view) {
			return
		}
	}
}

func (c *Client) sendToReplica(replicaID int, env transport.Envelope) bool {
	c.connsMu.RLock()
	rc := c.conns[replicaID]
	var conn *transport.Conn
	if rc != nil {
		conn = rc.conn
	}
	c.connsMu.RUnlock()
	if conn == nil {
		return false
	}
	return conn.Send(env)
}

func (c *Client) broadcastToReplicas(env transport.Envelope) {
	c.connsMu.RLock()
	conns := make([]*transport.Conn, 0, len(c.conns))
	for _, rc := range c.conns {
		if rc.conn != nil {
			conns = append(conns, rc.conn)
		}
	}
	c.connsMu.RUnlock()

	for _, conn := range conns {
		conn.Send(env)
	}
}

func (c *Client) maintainReplicaConn(rc *replicaConn) {
	for {
		select {
		case <-c.stopCh:
			return
		default:
		}

		raw, err := net.DialTimeout("tcp", rc.addr, 2*time.Second)
		if err != nil {
			select {
			case <-c.stopCh:
				return
			case <-time.After(150 * time.Millisecond):
				continue
			}
		}

		if tcpConn, ok := raw.(*net.TCPConn); ok {
			_ = tcpConn.SetNoDelay(true)
			_ = tcpConn.SetKeepAlive(true)
			_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
		}

		conn := transport.NewConn(raw, nil)
		helloPayload, _ := json.Marshal(protocol.ClientHello{MuxID: rc.muxID})
		conn.Send(transport.Envelope{
			Type:    protocol.MsgTypeClientHello,
			Payload: helloPayload,
		})

		c.connsMu.Lock()
		rc.raw = raw
		rc.conn = conn
		c.connsMu.Unlock()

		c.readReplicaReplies(rc.id, raw)

		c.connsMu.Lock()
		if rc.conn == conn {
			rc.conn = nil
			rc.raw = nil
		}
		c.connsMu.Unlock()
		_ = conn.Close()

		select {
		case <-c.stopCh:
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (c *Client) readReplicaReplies(replicaID int, raw net.Conn) {
	br := bufio.NewReaderSize(raw, 64*1024)
	for {
		env, err := transport.ReadEnvelope(br, nil)
		if err != nil {
			return
		}
		if env.Type != protocol.MsgTypeReply {
			continue
		}
		var reply protocol.Reply
		if err := json.Unmarshal(env.Payload, &reply); err != nil {
			continue
		}
		if reply.ReplicaID != replicaID {
			continue
		}
		c.handleReply(reply)
	}
}

func (c *Client) handleReply(reply protocol.Reply) {
	pub, ok := c.replicaPubs[reply.ReplicaID]
	if !ok {
		return
	}
	if !crypto.Verify(pub, reply.SigningBytes(), reply.Signature) {
		return
	}
	if protocol.ComputeResultDigest(reply.Response) != reply.ResultDigest {
		return
	}

	c.pendingMu.Lock()
	collector, exists := c.pending[reply.ReqID]
	c.pendingMu.Unlock()
	if !exists {
		return
	}

	collector.mu.Lock()
	defer collector.mu.Unlock()

	if collector.completed {
		return
	}
	if _, seen := collector.byReplica[reply.ReplicaID]; seen {
		return
	}
	collector.byReplica[reply.ReplicaID] = reply

	groupKey := fmt.Sprintf("%d|%s", reply.Response.StatusCode, reply.ResultDigest)
	collector.byDigest[groupKey]++
	if collector.byDigest[groupKey] >= collector.quorum {
		collector.completed = true
		select {
		case collector.doneCh <- reply:
		default:
		}
	}
}

// ExecuteWorkflow runs the full 6-step supply-chain workflow sequentially for one client,
// returning per-step latencies and any failure.
func (c *Client) ExecuteWorkflow(ctx context.Context, clientID, iterPrefix, packageID, signature string) ([]StepResult, error) {
	if packageID == "" {
		packageID = "PKG-001"
	}
	if signature == "" {
		signature = "sig_acme_electronics_001"
	}

	steps := make([]StepResult, 0, 6)

	// 1. Start Session
	reqID1 := fmt.Sprintf("%s-step1-start", iterPrefix)
	resp1, lat1, err := c.Execute(ctx, clientID, reqID1, app.AppRequest{
		Method: "POST",
		Path:   "/session/start",
		Body:   `{"operator_id":"OPR-001"}`,
	})
	steps = append(steps, StepResult{ReqID: reqID1, Step: "Start Session", Latency: lat1, Success: err == nil && resp1.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("start session: %w", err)
	}
	if resp1.StatusCode >= 400 {
		return steps, fmt.Errorf("start session HTTP %d: %s", resp1.StatusCode, resp1.Body)
	}
	var sessResp struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(resp1.Body), &sessResp); err != nil || sessResp.SessionID == "" {
		return steps, errors.New("start session: missing session_id")
	}
	sessionID := sessResp.SessionID

	// 2. Scan Package
	reqID2 := fmt.Sprintf("%s-step2-scan", iterPrefix)
	resp2, lat2, err := c.Execute(ctx, clientID, reqID2, app.AppRequest{
		Method: "POST",
		Path:   fmt.Sprintf("/session/%s/scan", sessionID),
		Body:   fmt.Sprintf(`{"package_id":%q}`, packageID),
	})
	steps = append(steps, StepResult{ReqID: reqID2, Step: "Scan Package", Latency: lat2, Success: err == nil && resp2.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("scan package: %w", err)
	}
	if resp2.StatusCode >= 400 {
		return steps, fmt.Errorf("scan package HTTP %d: %s", resp2.StatusCode, resp2.Body)
	}

	// 3. Validate Package
	reqID3 := fmt.Sprintf("%s-step3-validate", iterPrefix)
	resp3, lat3, err := c.Execute(ctx, clientID, reqID3, app.AppRequest{
		Method: "POST",
		Path:   fmt.Sprintf("/session/%s/validate", sessionID),
		Body:   fmt.Sprintf(`{"package_id":%q,"signature":%q}`, packageID, signature),
	})
	steps = append(steps, StepResult{ReqID: reqID3, Step: "Validate Package", Latency: lat3, Success: err == nil && resp3.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("validate package: %w", err)
	}
	if resp3.StatusCode >= 400 {
		return steps, fmt.Errorf("validate package HTTP %d: %s", resp3.StatusCode, resp3.Body)
	}

	// 4. Quality Check
	reqID4 := fmt.Sprintf("%s-step4-qc", iterPrefix)
	resp4, lat4, err := c.Execute(ctx, clientID, reqID4, app.AppRequest{
		Method: "POST",
		Path:   fmt.Sprintf("/session/%s/qc", sessionID),
		Body:   `{"passed":true,"issues":[]}`,
	})
	steps = append(steps, StepResult{ReqID: reqID4, Step: "Quality Check", Latency: lat4, Success: err == nil && resp4.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("quality check: %w", err)
	}
	if resp4.StatusCode >= 400 {
		return steps, fmt.Errorf("quality check HTTP %d: %s", resp4.StatusCode, resp4.Body)
	}

	// 5. Label Package
	reqID5 := fmt.Sprintf("%s-step5-label", iterPrefix)
	resp5, lat5, err := c.Execute(ctx, clientID, reqID5, app.AppRequest{
		Method: "POST",
		Path:   fmt.Sprintf("/session/%s/label", sessionID),
		Body:   `{"courier_id":"CUR-001"}`,
	})
	steps = append(steps, StepResult{ReqID: reqID5, Step: "Label Package", Latency: lat5, Success: err == nil && resp5.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("label package: %w", err)
	}
	if resp5.StatusCode >= 400 {
		return steps, fmt.Errorf("label package HTTP %d: %s", resp5.StatusCode, resp5.Body)
	}

	// 6. Commit Session
	reqID6 := fmt.Sprintf("%s-step6-commit", iterPrefix)
	resp6, lat6, err := c.Execute(ctx, clientID, reqID6, app.AppRequest{
		Method: "POST",
		Path:   fmt.Sprintf("/session/%s/commit", sessionID),
		Body:   `{}`,
	})
	steps = append(steps, StepResult{ReqID: reqID6, Step: "Commit Session", Latency: lat6, Success: err == nil && resp6.StatusCode < 400})
	if err != nil {
		return steps, fmt.Errorf("commit session: %w", err)
	}
	if resp6.StatusCode >= 400 {
		return steps, fmt.Errorf("commit session HTTP %d: %s", resp6.StatusCode, resp6.Body)
	}

	return steps, nil
}

// StepResult captures the outcome and latency of one PBFT-replicated workflow request.
type StepResult struct {
	ReqID   string
	Step    string
	Latency time.Duration
	Success bool
}
