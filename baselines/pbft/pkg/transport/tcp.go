package transport

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxFrameSize bounds a single length-prefixed frame (16 MiB).
	MaxFrameSize = 16 * 1024 * 1024
	sendQueueCap = 4096
	// A small per-replica dial pool avoids serially waiting on every peer when
	// larger PBFT clusters start, while keeping the startup connection burst
	// bounded across the cluster.
	peerDialConcurrency = 4
	peerDialTimeout     = 5 * time.Second
	peerWriteTimeout    = 15 * time.Second
	connWriteTimeout    = 10 * time.Second
)

// Envelope is the wire wrapper sent over length-prefixed TCP connections.
type Envelope struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// NetworkStats exposes raw transport counters for future network-overhead benchmarks.
type NetworkStats struct {
	BytesSent    int64 `json:"bytes_sent"`
	BytesRecv    int64 `json:"bytes_recv"`
	MessagesSent int64 `json:"messages_sent"`
	MessagesRecv int64 `json:"messages_recv"`
	QueueDrops   int64 `json:"queue_drops"`
}

// Metrics tracks atomic byte and message counters across connections.
type Metrics struct {
	bytesSent    atomic.Int64
	bytesRecv    atomic.Int64
	messagesSent atomic.Int64
	messagesRecv atomic.Int64
	queueDrops   atomic.Int64
}

// Snapshot returns a point-in-time copy of network metrics.
func (m *Metrics) Snapshot() NetworkStats {
	return NetworkStats{
		BytesSent:    m.bytesSent.Load(),
		BytesRecv:    m.bytesRecv.Load(),
		MessagesSent: m.messagesSent.Load(),
		MessagesRecv: m.messagesRecv.Load(),
		QueueDrops:   m.queueDrops.Load(),
	}
}

func (m *Metrics) addSent(n int) {
	if m != nil {
		m.bytesSent.Add(int64(n))
		m.messagesSent.Add(1)
	}
}

func (m *Metrics) addRecv(n int) {
	if m != nil {
		m.bytesRecv.Add(int64(n))
		m.messagesRecv.Add(1)
	}
}

func (m *Metrics) addQueueDrop() {
	if m != nil {
		m.queueDrops.Add(1)
	}
}

// WriteEnvelope serializes and writes a single length-prefixed Envelope.
func WriteEnvelope(w io.Writer, env Envelope, m *Metrics) error {
	data, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}
	if len(data) > MaxFrameSize {
		return fmt.Errorf("frame size %d exceeds limit %d", len(data), MaxFrameSize)
	}

	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))

	frame := make([]byte, 4+len(data))
	copy(frame[:4], lenBuf[:])
	copy(frame[4:], data)

	if err := writeFull(w, frame); err != nil {
		return err
	}
	m.addSent(len(frame))
	return nil
}

func writeFull(w io.Writer, buf []byte) error {
	for len(buf) > 0 {
		n, err := w.Write(buf)
		if err != nil {
			return err
		}
		buf = buf[n:]
	}
	return nil
}

// ReadEnvelope reads one length-prefixed Envelope from r.
func ReadEnvelope(r io.Reader, m *Metrics) (Envelope, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return Envelope{}, err
	}
	length := binary.BigEndian.Uint32(lenBuf[:])
	if length == 0 || length > MaxFrameSize {
		return Envelope{}, fmt.Errorf("invalid frame length: %d", length)
	}

	data := make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		return Envelope{}, err
	}

	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return Envelope{}, fmt.Errorf("unmarshal envelope: %w", err)
	}
	m.addRecv(4 + int(length))
	return env, nil
}

// Conn wraps a single TCP connection with a non-blocking send queue.
type Conn struct {
	raw     net.Conn
	sendCh  chan Envelope
	metrics *Metrics
	once    sync.Once
	done    chan struct{}
}

// NewConn wraps an accepted or dialed net.Conn and starts its writer loop.
func NewConn(raw net.Conn, metrics *Metrics) *Conn {
	c := &Conn{
		raw:     raw,
		sendCh:  make(chan Envelope, sendQueueCap),
		metrics: metrics,
		done:    make(chan struct{}),
	}
	go c.writeLoop()
	return c
}

// Send enqueues an envelope asynchronously; returns false if closed or full.
func (c *Conn) Send(env Envelope) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.sendCh <- env:
		return true
	case <-c.done:
		return false
	default:
		c.metrics.addQueueDrop()
		return false
	}
}

// RemoteAddr returns the remote TCP address string.
func (c *Conn) RemoteAddr() string {
	return c.raw.RemoteAddr().String()
}

// Close closes the underlying connection and stops the writer loop.
func (c *Conn) Close() error {
	var err error
	c.once.Do(func() {
		close(c.done)
		err = c.raw.Close()
	})
	return err
}

func (c *Conn) writeLoop() {
	bw := bufio.NewWriterSize(c.raw, 64*1024)
	for {
		select {
		case <-c.done:
			return
		case env := <-c.sendCh:
			_ = c.raw.SetWriteDeadline(time.Now().Add(connWriteTimeout))
			if err := WriteEnvelope(bw, env, c.metrics); err != nil {
				_ = c.Close()
				return
			}
			// Drain queued envelopes before flushing to amortize syscalls under concurrency.
			for drained := 0; drained < 64; drained++ {
				select {
				case next := <-c.sendCh:
					if err := WriteEnvelope(bw, next, c.metrics); err != nil {
						_ = c.Close()
						return
					}
				default:
					drained = 64
				}
			}
			if err := bw.Flush(); err != nil {
				_ = c.Close()
				return
			}
		}
	}
}

// Server listens for incoming framed TCP connections.
type Server struct {
	listener  net.Listener
	metrics   *Metrics
	onMessage func(*Conn, Envelope)
	onClose   func(*Conn)
	wg        sync.WaitGroup
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	conns     map[*Conn]struct{}
}

// NewServer binds to addr and prepares a framed TCP server.
func NewServer(addr string, metrics *Metrics, onMessage func(*Conn, Envelope), onClose func(*Conn)) (*Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	return &Server{
		listener:  ln,
		metrics:   metrics,
		onMessage: onMessage,
		onClose:   onClose,
		done:      make(chan struct{}),
		conns:     make(map[*Conn]struct{}),
	}, nil
}

// Addr returns the bound listener address (useful when binding :0 in tests).
func (s *Server) Addr() string {
	return s.listener.Addr().String()
}

// Serve accepts incoming connections until Stop is called.
func (s *Server) Serve() {
	for {
		raw, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
				continue
			}
		}
		if tcpConn, ok := raw.(*net.TCPConn); ok {
			_ = tcpConn.SetNoDelay(true)
			_ = tcpConn.SetKeepAlive(true)
			_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
		}
		conn := NewConn(raw, s.metrics)

		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go s.readLoop(conn)
	}
}

func (s *Server) readLoop(conn *Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()

		_ = conn.Close()

		if s.onClose != nil {
			s.onClose(conn)
		}
	}()

	br := bufio.NewReaderSize(conn.raw, 64*1024)
	for {
		env, err := ReadEnvelope(br, s.metrics)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				select {
				case <-s.done:
					return
				default:
				}
			}
			return
		}
		if s.onMessage != nil {
			s.onMessage(conn, env)
		}
	}
}

// Stop stops accepting new connections and waits for active handlers.
func (s *Server) Stop() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.listener.Close()
	})
	// s.wg.Wait()

	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()

	s.wg.Wait()
}

// PeerMesh maintains persistent, auto-reconnecting TCP links to all peer replicas.
type PeerMesh struct {
	selfID  int
	peers   map[int]*peerLink
	metrics *Metrics
	dialSem chan struct{}
	done    chan struct{}
	once    sync.Once
}

type peerLink struct {
	id int
	// addr is replaced with the numeric remote IP after the first successful
	// dial. This avoids depending on Docker DNS for subsequent reconnects.
	addr      string
	sendCh    chan Envelope
	metrics   *Metrics
	dialSem   chan struct{}
	connected atomic.Bool
	done      chan struct{}
}

// NewPeerMesh creates a PeerMesh for selfID targeting all peers in peerAddrs.
func NewPeerMesh(selfID int, peerAddrs map[int]string, metrics *Metrics) *PeerMesh {
	pm := &PeerMesh{
		selfID:  selfID,
		peers:   make(map[int]*peerLink, len(peerAddrs)),
		metrics: metrics,
		dialSem: make(chan struct{}, peerDialConcurrency),
		done:    make(chan struct{}),
	}
	for id, addr := range peerAddrs {
		if id == selfID {
			continue
		}
		link := &peerLink{
			id:      id,
			addr:    addr,
			sendCh:  make(chan Envelope, sendQueueCap),
			metrics: metrics,
			dialSem: pm.dialSem,
			done:    pm.done,
		}
		pm.peers[id] = link
		go link.run()
	}
	return pm
}

// PeerLinkStatus returns the number of established outbound peer links and the
// configured peer count. Peer links connect eagerly so Docker DNS and socket
// setup finish before the benchmark workload starts.
func (pm *PeerMesh) PeerLinkStatus() (connected, total int) {
	for _, link := range pm.peers {
		total++
		if link.connected.Load() {
			connected++
		}
	}
	return connected, total
}

// Send enqueues env to peer targetID without blocking consensus threads.
func (pm *PeerMesh) Send(targetID int, env Envelope) {
	link, ok := pm.peers[targetID]
	if !ok {
		return
	}
	select {
	case link.sendCh <- env:
	default:
		// Keep the caller nonblocking. Envelopes accepted into the queue are
		// retried by peerLink.run until the peer is reachable.
		pm.metrics.addQueueDrop()
	}
}

// Broadcast sends env to all peers in the mesh.
func (pm *PeerMesh) Broadcast(env Envelope) {
	for id := range pm.peers {
		pm.Send(id, env)
	}
}

// Close shuts down all peer writer loops.
func (pm *PeerMesh) Close() {
	pm.once.Do(func() {
		close(pm.done)
	})
}

func (p *peerLink) run() {
	var raw net.Conn
	var bw *bufio.Writer

	closeConn := func() {
		if raw != nil {
			_ = raw.Close()
			raw = nil
			bw = nil
			p.connected.Store(false)
		}
	}
	defer closeConn()
	retryDelay := 50 * time.Millisecond

	for {
		if raw == nil {
			select {
			case p.dialSem <- struct{}{}:
			case <-p.done:
				return
			}

			conn, err := p.dial()
			<-p.dialSem
			if err != nil {
				if !p.waitRetry(retryDelay) {
					return
				}
				retryDelay = growRetryDelay(retryDelay)
				continue
			}
			if tcpConn, ok := conn.(*net.TCPConn); ok {
				_ = tcpConn.SetNoDelay(true)
				_ = tcpConn.SetKeepAlive(true)
				_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
			}
			raw = conn
			bw = bufio.NewWriterSize(raw, 64*1024)
			p.connected.Store(true)
			retryDelay = 50 * time.Millisecond
		}

		var batch []Envelope
		select {
		case <-p.done:
			return
		case env := <-p.sendCh:
			batch = append(batch, env)
		}

	drainBatch:
		for len(batch) < 64 {
			select {
			case next := <-p.sendCh:
				batch = append(batch, next)
			default:
				break drainBatch
			}
		}

		for {
			select {
			case <-p.done:
				return
			default:
			}

			if raw == nil {
				select {
				case p.dialSem <- struct{}{}:
				case <-p.done:
					return
				}
				conn, err := p.dial()
				<-p.dialSem
				if err != nil {
					if !p.waitRetry(retryDelay) {
						return
					}
					retryDelay = growRetryDelay(retryDelay)
					continue
				}
				if tcpConn, ok := conn.(*net.TCPConn); ok {
					_ = tcpConn.SetNoDelay(true)
					_ = tcpConn.SetKeepAlive(true)
					_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
				}
				raw = conn
				bw = bufio.NewWriterSize(raw, 64*1024)
				p.connected.Store(true)
			}

			_ = raw.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
			writeFailed := false
			for _, env := range batch {
				if err := WriteEnvelope(bw, env, p.metrics); err != nil {
					writeFailed = true
					break
				}
			}
			if !writeFailed {
				writeFailed = bw.Flush() != nil
			}
			if !writeFailed {
				retryDelay = 50 * time.Millisecond
				break
			}

			closeConn()
			if !p.waitRetry(retryDelay) {
				return
			}
			retryDelay = growRetryDelay(retryDelay)
		}
	}
}

// dial resolves a service name on the first successful connection and caches
// the peer's numeric address for all later reconnection attempts.
func (p *peerLink) dial() (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", p.addr, peerDialTimeout)
	if err != nil {
		return nil, err
	}
	p.addr = conn.RemoteAddr().String()
	return conn, nil
}

func growRetryDelay(delay time.Duration) time.Duration {
	const maxDelay = time.Second
	delay *= 2
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

func (p *peerLink) waitRetry(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-p.done:
		return false
	case <-timer.C:
		return true
	}
}
