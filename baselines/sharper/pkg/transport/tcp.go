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
)

// Envelope is the wire wrapper sent over length-prefixed TCP connections.
type Envelope struct {
	Type    string          `json:"type"`
	Scope   string          `json:"scope,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// NetworkStats exposes raw transport counters for future network-overhead benchmarks.
type NetworkStats struct {
	BytesSent                int64 `json:"bytes_sent"`
	BytesRecv                int64 `json:"bytes_recv"`
	MessagesSent             int64 `json:"messages_sent"`
	MessagesRecv             int64 `json:"messages_recv"`
	IntraShardBytesSent      int64 `json:"intra_shard_bytes_sent"`
	IntraShardBytesRecv      int64 `json:"intra_shard_bytes_recv"`
	IntraShardMessagesSent   int64 `json:"intra_shard_messages_sent"`
	IntraShardMessagesRecv   int64 `json:"intra_shard_messages_recv"`
	CrossShardBytesSent      int64 `json:"cross_shard_bytes_sent"`
	CrossShardBytesRecv      int64 `json:"cross_shard_bytes_recv"`
	CrossShardMessagesSent   int64 `json:"cross_shard_messages_sent"`
	CrossShardMessagesRecv   int64 `json:"cross_shard_messages_recv"`
	IntraShardBytes          int64 `json:"intra_shard_bytes"`
	CrossShardBytes          int64 `json:"cross_shard_bytes"`
}

// Metrics tracks atomic byte and message counters across connections.
type Metrics struct {
	bytesSent    atomic.Int64
	bytesRecv    atomic.Int64
	messagesSent atomic.Int64
	messagesRecv atomic.Int64
	intraBytesSent atomic.Int64
	intraBytesRecv atomic.Int64
	intraMessagesSent atomic.Int64
	intraMessagesRecv atomic.Int64
	crossBytesSent atomic.Int64
	crossBytesRecv atomic.Int64
	crossMessagesSent atomic.Int64
	crossMessagesRecv atomic.Int64
}

// Snapshot returns a point-in-time copy of network metrics.
func (m *Metrics) Snapshot() NetworkStats {
	return NetworkStats{
		BytesSent:    m.bytesSent.Load(),
		BytesRecv:    m.bytesRecv.Load(),
		MessagesSent: m.messagesSent.Load(),
		MessagesRecv: m.messagesRecv.Load(),
		IntraShardBytesSent: m.intraBytesSent.Load(),
		IntraShardBytesRecv: m.intraBytesRecv.Load(),
		IntraShardMessagesSent: m.intraMessagesSent.Load(),
		IntraShardMessagesRecv: m.intraMessagesRecv.Load(),
		CrossShardBytesSent: m.crossBytesSent.Load(),
		CrossShardBytesRecv: m.crossBytesRecv.Load(),
		CrossShardMessagesSent: m.crossMessagesSent.Load(),
		CrossShardMessagesRecv: m.crossMessagesRecv.Load(),
		IntraShardBytes: m.intraBytesSent.Load() + m.intraBytesRecv.Load(),
		CrossShardBytes: m.crossBytesSent.Load() + m.crossBytesRecv.Load(),
	}
}

func (m *Metrics) addSent(n int, scope string) {
	if m != nil {
		m.bytesSent.Add(int64(n))
		m.messagesSent.Add(1)
		switch scope {
		case "intra_shard":
			m.intraBytesSent.Add(int64(n))
			m.intraMessagesSent.Add(1)
		case "cross_shard":
			m.crossBytesSent.Add(int64(n))
			m.crossMessagesSent.Add(1)
		}
	}
}

func (m *Metrics) addRecv(n int, scope string) {
	if m != nil {
		m.bytesRecv.Add(int64(n))
		m.messagesRecv.Add(1)
		switch scope {
		case "intra_shard":
			m.intraBytesRecv.Add(int64(n))
			m.intraMessagesRecv.Add(1)
		case "cross_shard":
			m.crossBytesRecv.Add(int64(n))
			m.crossMessagesRecv.Add(1)
		}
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
	m.addSent(len(frame), env.Scope)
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
	m.addRecv(4+int(length), env.Scope)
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
			_ = c.raw.SetWriteDeadline(time.Now().Add(5 * time.Second))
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
	connMu    sync.Mutex
	conns     map[*Conn]struct{}
	wg        sync.WaitGroup
	done      chan struct{}
	closeOnce sync.Once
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
		conns:     make(map[*Conn]struct{}),
		done:      make(chan struct{}),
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
		s.connMu.Lock()
		select {
		case <-s.done:
			s.connMu.Unlock()
			_ = conn.Close()
			return
		default:
		}
		s.conns[conn] = struct{}{}
		s.wg.Add(1)
		s.connMu.Unlock()
		go s.readLoop(conn)
	}
}

func (s *Server) readLoop(conn *Conn) {
	defer s.wg.Done()
	defer func() {
		_ = conn.Close()
		s.connMu.Lock()
		delete(s.conns, conn)
		s.connMu.Unlock()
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
		s.connMu.Lock()
		for conn := range s.conns { _ = conn.Close() }
		s.connMu.Unlock()
	})
	s.wg.Wait()
}

// PeerMesh maintains persistent, auto-reconnecting TCP links to all peer replicas.
type PeerMesh struct {
	selfID  int
	peers   map[int]*peerLink
	metrics *Metrics
	done    chan struct{}
	once    sync.Once
}

type peerLink struct {
	id      int
	addr    string
	sendCh  chan Envelope
	metrics *Metrics
	done    chan struct{}
}

// NewPeerMesh creates a PeerMesh for selfID targeting all peers in peerAddrs.
func NewPeerMesh(selfID int, peerAddrs map[int]string, metrics *Metrics) *PeerMesh {
	pm := &PeerMesh{
		selfID:  selfID,
		peers:   make(map[int]*peerLink, len(peerAddrs)),
		metrics: metrics,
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
			done:    pm.done,
		}
		pm.peers[id] = link
		go link.run()
	}
	return pm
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
		// Drop the new envelope on overflow so healthy replicas never stall on a peer.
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
		}
	}
	defer closeConn()

	for {
		select {
		case <-p.done:
			return
		case env := <-p.sendCh:
			if raw == nil {
				conn, err := net.DialTimeout("tcp", p.addr, 2*time.Second)
				if err != nil {
					// Peer unreachable; briefly wait and drop stale message if still down on retry.
					time.Sleep(50 * time.Millisecond)
					conn, err = net.DialTimeout("tcp", p.addr, 1*time.Second)
					if err != nil {
						continue
					}
				}
				if tcpConn, ok := conn.(*net.TCPConn); ok {
					_ = tcpConn.SetNoDelay(true)
					_ = tcpConn.SetKeepAlive(true)
					_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
				}
				raw = conn
				bw = bufio.NewWriterSize(raw, 64*1024)
			}

			_ = raw.SetWriteDeadline(time.Now().Add(3 * time.Second))
			if err := WriteEnvelope(bw, env, p.metrics); err != nil {
				closeConn()
				continue
			}

			for drained := 0; drained < 64; drained++ {
				select {
				case next := <-p.sendCh:
					if err := WriteEnvelope(bw, next, p.metrics); err != nil {
						closeConn()
						break
					}
				default:
					drained = 64
				}
				if raw == nil {
					break
				}
			}

			if raw != nil {
				if err := bw.Flush(); err != nil {
					closeConn()
				}
			}
		}
	}
}
