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
	"strconv"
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
// each operation only after collecting a safe matching signed Reply quorum.
type Client struct {
	cfg         *config.ClusterConfig
	muxID       string
	replicaPubs map[int]ed25519.PublicKey

	connsMu sync.RWMutex
	conns   map[int]*replicaConn
	dialSem chan struct{}

	pendingMu sync.Mutex
	pending   map[string]*replyCollector

	currentView atomic.Uint64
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
	ready bool
	done  chan struct{}
}

type replyCollector struct {
	reqID             string
	quorum            int
	expectedReplicas  int
	waitForAllReplies bool
	mu                sync.Mutex
	byReplica         map[int]protocol.Reply
	byDigest          map[string]int
	byDigestReply     map[string]protocol.Reply
	doneCh            chan protocol.Reply
	completed         bool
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
		dialSem:     make(chan struct{}, 4),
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

	// Wait for replicas to confirm that ClientHello was processed and their
	// reply routes are registered. A live TCP socket alone does not confirm this.
	readyTarget := cfg.ReplyQuorum()
	if cfg.WaitForAllReplies {
		readyTarget = cfg.N
	}
	connectionWait := 30 * time.Second
	if cfg.WaitForAllReplies {
		connectionWait = time.Duration(cfg.N) * 5 * time.Second
		if connectionWait < 60*time.Second {
			connectionWait = 60 * time.Second
		}
		if connectionWait > 5*time.Minute {
			connectionWait = 5 * time.Minute
		}
	}
	deadline := time.Now().Add(connectionWait)
	for time.Now().Before(deadline) {
		if c.ReadyReplicas() >= readyTarget {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ready := c.ReadyReplicas(); ready < readyTarget {
		unready := c.UnreadyReplicaIDs()
		c.Close()
		return nil, fmt.Errorf("received client-ready acknowledgements from %d/%d replicas, need %d for the configured reply policy; unready replica IDs %v", ready, cfg.N, readyTarget, unready)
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

// ReadyReplicas reports how many replicas have confirmed the client's reply route.
func (c *Client) ReadyReplicas() int {
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()
	count := 0
	for _, rc := range c.conns {
		if rc.ready {
			count++
		}
	}
	return count
}

// UnreadyReplicaIDs returns replicas that have not confirmed this client's reply route.
func (c *Client) UnreadyReplicaIDs() []int {
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()
	ids := make([]int, 0, len(c.conns))
	for id, rc := range c.conns {
		if rc == nil || !rc.ready {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	return ids
}

// ReplicaPersistenceURLs returns each connected replica's persistence-status URL.
// The host is taken from the established TCP connection so Docker DNS is not
// involved in the gateway's repeated status checks.
func (c *Client) ReplicaPersistenceURLs() (map[int]string, error) {
	urls := make(map[int]string, len(c.cfg.Replicas))
	c.connsMu.RLock()
	defer c.connsMu.RUnlock()
	for _, replica := range c.cfg.Replicas {
		rc := c.conns[replica.ID]
		if rc == nil || rc.raw == nil || !rc.ready {
			return nil, fmt.Errorf("replica %d has no ready client connection", replica.ID)
		}
		host, _, err := net.SplitHostPort(rc.raw.RemoteAddr().String())
		if err != nil {
			return nil, fmt.Errorf("read replica %d connection address: %w", replica.ID, err)
		}
		addr := net.JoinHostPort(host, strconv.Itoa(replica.HTTPPort))
		urls[replica.ID] = "http://" + addr + "/status/persistence"
	}
	return urls, nil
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

// Execute sends op through full PBFT consensus and waits for a matching reply quorum.
// Returned latency is strictly L = t_res - t_req.
func (c *Client) Execute(ctx context.Context, clientID, reqID string, op app.AppRequest) (app.AppResponse, time.Duration, error) {
	reply, latency, err := c.execute(ctx, clientID, reqID, op, c.cfg.WaitForAllReplies, !c.cfg.WaitForAllReplies)
	return reply.Response, latency, err
}

// ExecuteQuorum returns after a safe matching PBFT reply quorum is received.
// The gateway can then use the reply sequence to wait for every replica's
// bbolt persistence without tying durability to client-reply delivery.
func (c *Client) ExecuteQuorum(ctx context.Context, clientID, reqID string, op app.AppRequest) (app.AppResponse, uint64, time.Duration, error) {
	reply, latency, err := c.execute(ctx, clientID, reqID, op, false, false)
	return reply.Response, reply.Seq, latency, err
}

func (c *Client) execute(ctx context.Context, clientID, reqID string, op app.AppRequest, waitForAllReplies, fallbackBroadcast bool) (protocol.Reply, time.Duration, error) {
	if reqID == "" {
		reqID = c.NextReqID(clientID)
	}

	collector := &replyCollector{
		reqID:             reqID,
		quorum:            c.cfg.ReplyQuorum(),
		expectedReplicas:  c.cfg.N,
		waitForAllReplies: waitForAllReplies,
		byReplica:         make(map[int]protocol.Reply, c.cfg.N),
		byDigest:          make(map[string]int),
		byDigestReply:     make(map[string]protocol.Reply),
		doneCh:            make(chan protocol.Reply, 1),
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
		return protocol.Reply{}, 0, fmt.Errorf("marshal request: %w", err)
	}
	env := transport.Envelope{
		Type:    protocol.MsgTypeRequest,
		Payload: raw,
	}
	var recoveryEnv *transport.Envelope
	if waitForAllReplies {
		recoveryPayload, err := json.Marshal(protocol.ReplyRecovery{
			ClientID: clientID,
			MuxID:    c.muxID,
			ReqID:    reqID,
		})
		if err != nil {
			return protocol.Reply{}, 0, fmt.Errorf("marshal reply recovery request: %w", err)
		}
		recovery := transport.Envelope{Type: protocol.MsgTypeReplyRecovery, Payload: recoveryPayload}
		recoveryEnv = &recovery
	}

	primaryID := c.cfg.PrimaryForView(c.currentView.Load())
	c.sendToReplica(primaryID, env)

	// Retry the current primary and, under the all-replica persistence policy,
	// ask only replicas that have not replied to resend a cached committed reply.
	const primaryRetryInterval = 5 * time.Second
	retryTicker := time.NewTicker(primaryRetryInterval)
	defer retryTicker.Stop()

	// The all-replica persistence policy uses a reply-recovery message for
	// missing replicas. It avoids forwarding duplicate application requests
	// through every backup while still repairing a lost client reply.
	var fallbackBroadcastC <-chan time.Time
	if fallbackBroadcast {
		fallbackBroadcastInterval := time.Duration(c.cfg.ViewChangeTimeoutMs/2) * time.Millisecond
		if fallbackBroadcastInterval < 500*time.Millisecond {
			fallbackBroadcastInterval = 500 * time.Millisecond
		}
		fallbackBroadcastTicker := time.NewTicker(fallbackBroadcastInterval)
		defer fallbackBroadcastTicker.Stop()
		fallbackBroadcastC = fallbackBroadcastTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			received, bestMatch := collector.progress()
			requiredReplies := collector.quorum
			if collector.waitForAllReplies {
				requiredReplies = collector.expectedReplicas
			}
			return protocol.Reply{}, time.Since(tReq), fmt.Errorf(
				"pbft reply timeout (%s): received %d/%d required replies, best matching group %d/%d quorum: %w",
				reqID, received, requiredReplies, bestMatch, collector.quorum, ctx.Err(),
			)
		case reply := <-collector.doneCh:
			latency := time.Since(tReq)
			c.updateView(reply.View)
			return reply, latency, nil
		case <-retryTicker.C:
			c.sendToReplica(primaryID, env)
			if recoveryEnv != nil {
				for _, replicaID := range collector.missingReplicaIDs(c.cfg.Replicas) {
					c.sendToReplica(replicaID, *recoveryEnv)
				}
			}
		case <-fallbackBroadcastC:
			c.broadcastToReplicas(env)
		}
	}
}

func (collector *replyCollector) progress() (received, bestMatch int) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	received = len(collector.byReplica)
	for _, matching := range collector.byDigest {
		if matching > bestMatch {
			bestMatch = matching
		}
	}
	return received, bestMatch
}

func (collector *replyCollector) missingReplicaIDs(replicas []config.ReplicaConfig) []int {
	collector.mu.Lock()
	defer collector.mu.Unlock()

	missing := make([]int, 0, len(replicas)-len(collector.byReplica))
	for _, replica := range replicas {
		if _, received := collector.byReplica[replica.ID]; !received {
			missing = append(missing, replica.ID)
		}
	}
	return missing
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

		select {
		case c.dialSem <- struct{}{}:
		case <-c.stopCh:
			return
		}
		raw, err := net.DialTimeout("tcp", rc.addr, 2*time.Second)
		<-c.dialSem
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
		// Cache the resolved IP so a transient Docker DNS timeout cannot prevent
		// this reply channel from reconnecting.
		rc.addr = raw.RemoteAddr().String()
		rc.raw = raw
		rc.conn = conn
		rc.ready = false
		c.connsMu.Unlock()

		c.readReplicaReplies(rc.id, conn, raw)

		c.connsMu.Lock()
		if rc.conn == conn {
			rc.conn = nil
			rc.raw = nil
			rc.ready = false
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

func (c *Client) readReplicaReplies(replicaID int, conn *transport.Conn, raw net.Conn) {
	br := bufio.NewReaderSize(raw, 64*1024)
	for {
		env, err := transport.ReadEnvelope(br, nil)
		if err != nil {
			return
		}
		if env.Type == protocol.MsgTypeClientReady {
			var ready protocol.ClientReady
			if json.Unmarshal(env.Payload, &ready) == nil && ready.MuxID == c.muxID {
				c.connsMu.Lock()
				if rc := c.conns[replicaID]; rc != nil && rc.conn == conn {
					rc.ready = true
				}
				c.connsMu.Unlock()
			}
			continue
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
	if _, exists := collector.byDigestReply[groupKey]; !exists {
		collector.byDigestReply[groupKey] = reply
	}
	if !collector.waitForAllReplies || len(collector.byReplica) == collector.expectedReplicas {
		for resultGroup, matching := range collector.byDigest {
			if matching < collector.quorum {
				continue
			}
			collector.completed = true
			select {
			case collector.doneCh <- collector.byDigestReply[resultGroup]:
			default:
			}
			break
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
