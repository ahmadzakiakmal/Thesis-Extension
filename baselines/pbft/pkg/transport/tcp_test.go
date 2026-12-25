package transport

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestPeerMeshRetriesMessageUntilPeerAvailable(t *testing.T) {
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve peer address: %v", err)
	}
	addr := reservation.Addr().String()
	if err := reservation.Close(); err != nil {
		t.Fatalf("release peer address: %v", err)
	}

	mesh := NewPeerMesh(0, map[int]string{1: addr}, &Metrics{})
	defer mesh.Close()

	want := Envelope{Type: "test", Payload: json.RawMessage(`{"id":1}`)}
	mesh.Send(1, want)
	// Let the first connection attempts fail before making the peer available.
	time.Sleep(150 * time.Millisecond)

	received := make(chan Envelope, 1)
	server, err := NewServer(addr, &Metrics{}, func(_ *Conn, env Envelope) {
		select {
		case received <- env:
		default:
		}
	}, nil)
	if err != nil {
		t.Fatalf("start peer server: %v", err)
	}
	go server.Serve()
	defer server.Stop()

	select {
	case got := <-received:
		if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("received envelope %#v, want %#v", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("peer mesh dropped the message instead of retrying after the peer became available")
	}
}

func TestPeerMeshConnectsBeforeFirstMessage(t *testing.T) {
	received := make(chan Envelope, 1)
	server, err := NewServer("127.0.0.1:0", &Metrics{}, func(_ *Conn, env Envelope) {
		select {
		case received <- env:
		default:
		}
	}, nil)
	if err != nil {
		t.Fatalf("start peer server: %v", err)
	}
	go server.Serve()
	defer server.Stop()

	mesh := NewPeerMesh(0, map[int]string{1: server.Addr()}, &Metrics{})
	defer mesh.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		connected, total := mesh.PeerLinkStatus()
		if connected == 1 && total == 1 {
			want := Envelope{Type: "test", Payload: json.RawMessage(`{"warm":true}`)}
			mesh.Send(1, want)
			select {
			case got := <-received:
				if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) {
					t.Fatalf("received envelope %#v, want %#v", got, want)
				}
				return
			case <-time.After(time.Second):
				t.Fatal("preconnected peer did not receive the first message")
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("peer mesh did not connect before the first message")
}

func TestPeerLinkCachesResolvedAddressAfterDial(t *testing.T) {
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen on localhost: %v", err)
	}
	defer listener.Close()

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split listener address: %v", err)
	}
	link := &peerLink{addr: net.JoinHostPort("localhost", port)}
	conn, err := link.dial()
	if err != nil {
		t.Fatalf("dial localhost peer: %v", err)
	}
	defer conn.Close()

	host, cachedPort, err := net.SplitHostPort(link.addr)
	if err != nil {
		t.Fatalf("split cached peer address %q: %v", link.addr, err)
	}
	if net.ParseIP(host) == nil {
		t.Fatalf("cached address %q still contains a hostname", link.addr)
	}
	if cachedPort != port {
		t.Fatalf("cached address port = %s, want %s", cachedPort, port)
	}
}
