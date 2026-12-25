package client

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	pbftcrypto "github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/protocol"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/transport"
)

func TestWaitForAllRepliesRequiresEveryReplicaAndOnlyNMinusFAgreement(t *testing.T) {
	cfg, err := config.DefaultClusterConfig(4, "", 0, 0, 0)
	if err != nil {
		t.Fatalf("create config: %v", err)
	}
	cfg.WaitForAllReplies = true

	client := &Client{
		cfg:         cfg,
		replicaPubs: make(map[int]ed25519.PublicKey, cfg.N),
		pending:     make(map[string]*replyCollector),
	}
	collector := &replyCollector{
		reqID:             "all-replies-test",
		quorum:            cfg.ReplyQuorum(),
		expectedReplicas:  cfg.N,
		waitForAllReplies: true,
		byReplica:         make(map[int]protocol.Reply, cfg.N),
		byDigest:          make(map[string]int),
		byDigestReply:     make(map[string]protocol.Reply),
		doneCh:            make(chan protocol.Reply, 1),
	}
	client.pending[collector.reqID] = collector

	for replicaID := 0; replicaID < cfg.N; replicaID++ {
		keyPair := pbftcrypto.DeriveReplicaKeyPair(cfg.ClusterName, replicaID)
		client.replicaPubs[replicaID] = keyPair.PublicKey
		response := app.AppResponse{StatusCode: 200, Body: `{"result":"same"}`}
		if replicaID == cfg.N-1 {
			response.Body = `{"result":"different"}`
		}
		reply := protocol.Reply{
			View:         0,
			Seq:          1,
			ClientID:     "test-client",
			MuxID:        "all-replies-test-mux",
			ReqID:        collector.reqID,
			ReplicaID:    replicaID,
			Response:     response,
			ResultDigest: protocol.ComputeResultDigest(response),
		}
		reply.Signature = pbftcrypto.Sign(keyPair.PrivateKey, reply.SigningBytes())
		client.handleReply(reply)

		if replicaID < cfg.N-1 {
			select {
			case <-collector.doneCh:
				t.Fatalf("client completed after %d/%d replica replies", replicaID+1, cfg.N)
			default:
			}
		}
	}

	select {
	case got := <-collector.doneCh:
		if got.Response.Body != `{"result":"same"}` {
			t.Fatalf("completed with response %q, want the matching-quorum response", got.Response.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("client did not complete after all replicas replied")
	}
}

func TestExecuteAllReplyPolicyRetriesPrimaryAndRecoversMissingReplies(t *testing.T) {
	cfg, err := config.DefaultClusterConfig(4, "", 0, 0, 0)
	if err != nil {
		t.Fatalf("create config: %v", err)
	}
	cfg.ViewChangeTimeoutMs = 10000
	cfg.WaitForAllReplies = true

	var requestCounts [4]atomic.Int64
	var recoveryCounts [4]atomic.Int64
	servers := make([]*transport.Server, len(cfg.Replicas))
	for i := range cfg.Replicas {
		replicaID := i
		server, err := transport.NewServer("127.0.0.1:0", nil, func(conn *transport.Conn, env transport.Envelope) {
			if acknowledgeClientHello(conn, env) {
				return
			}
			if env.Type == protocol.MsgTypeRequest {
				requestCounts[replicaID].Add(1)
			} else if env.Type == protocol.MsgTypeReplyRecovery {
				recoveryCounts[replicaID].Add(1)
				var recovery protocol.ReplyRecovery
				if json.Unmarshal(env.Payload, &recovery) != nil {
					return
				}
				response := app.AppResponse{StatusCode: 201, Body: `{"ok":true}`}
				reply := protocol.Reply{
					View:         0,
					Seq:          1,
					ClientID:     recovery.ClientID,
					MuxID:        recovery.MuxID,
					ReqID:        recovery.ReqID,
					ReplicaID:    replicaID,
					Response:     response,
					ResultDigest: protocol.ComputeResultDigest(response),
				}
				keyPair := pbftcrypto.DeriveReplicaKeyPair(cfg.ClusterName, replicaID)
				reply.Signature = pbftcrypto.Sign(keyPair.PrivateKey, reply.SigningBytes())
				payload, marshalErr := json.Marshal(reply)
				if marshalErr == nil {
					conn.Send(transport.Envelope{Type: protocol.MsgTypeReply, Payload: payload})
				}
			}
		}, nil)
		if err != nil {
			for _, started := range servers {
				if started != nil {
					started.Stop()
				}
			}
			t.Fatalf("start replica %d server: %v", i, err)
		}
		servers[i] = server
		go server.Serve()

		host, portText, err := net.SplitHostPort(server.Addr())
		if err != nil {
			t.Fatalf("parse replica %d address: %v", i, err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			t.Fatalf("parse replica %d port: %v", i, err)
		}
		cfg.Replicas[i].Host = host
		cfg.Replicas[i].ClientPort = port
	}
	defer func() {
		for _, server := range servers {
			server.Stop()
		}
	}()

	client, err := NewClient(cfg, "retry-test")
	if err != nil {
		t.Fatalf("create PBFT client: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	response, _, err := client.Execute(ctx, "test-client", "retry-test-req", app.AppRequest{
		Method: "POST",
		Path:   "/test",
	})
	if err != nil {
		t.Fatalf("Execute failed despite recovering every replica reply: %v", err)
	}
	if response.StatusCode != 201 {
		t.Fatalf("reply status=%d, want 201", response.StatusCode)
	}

	if got := requestCounts[0].Load(); got < 2 {
		t.Fatalf("primary got %d requests, want initial request and retry", got)
	}
	for replicaID := 1; replicaID < len(requestCounts); replicaID++ {
		if got := requestCounts[replicaID].Load(); got != 0 {
			t.Fatalf("backup %d got %d duplicate requests, want retries sent to the primary only", replicaID, got)
		}
		if got := recoveryCounts[replicaID].Load(); got == 0 {
			t.Fatalf("backup %d got no reply-recovery request", replicaID)
		}
	}
}

func TestExecuteQuorumReturnsMatchingReplicaSequence(t *testing.T) {
	cfg, err := config.DefaultClusterConfig(4, "", 0, 0, 0)
	if err != nil {
		t.Fatalf("create config: %v", err)
	}
	cfg.WaitForAllReplies = true

	var mu sync.Mutex
	serverConns := make(map[int]*transport.Conn, cfg.N)
	servers := make([]*transport.Server, cfg.N)
	for i := range cfg.Replicas {
		replicaID := i
		server, err := transport.NewServer("127.0.0.1:0", nil, func(conn *transport.Conn, env transport.Envelope) {
			if env.Type == protocol.MsgTypeClientHello {
				var hello protocol.ClientHello
				if json.Unmarshal(env.Payload, &hello) != nil {
					return
				}
				mu.Lock()
				serverConns[replicaID] = conn
				mu.Unlock()
				payload, marshalErr := json.Marshal(protocol.ClientReady{MuxID: hello.MuxID})
				if marshalErr == nil {
					conn.Send(transport.Envelope{Type: protocol.MsgTypeClientReady, Payload: payload})
				}
				return
			}
			if env.Type != protocol.MsgTypeRequest || replicaID != 0 {
				return
			}
			var request protocol.ClientRequest
			if json.Unmarshal(env.Payload, &request) != nil {
				return
			}
			mu.Lock()
			conns := make(map[int]*transport.Conn, cfg.ReplyQuorum())
			for id := 0; id < cfg.ReplyQuorum(); id++ {
				conns[id] = serverConns[id]
			}
			mu.Unlock()
			response := app.AppResponse{StatusCode: 201, Body: `{"ok":true}`}
			for id, replicaConn := range conns {
				if replicaConn == nil {
					return
				}
				keyPair := pbftcrypto.DeriveReplicaKeyPair(cfg.ClusterName, id)
				reply := protocol.Reply{
					View:         0,
					Seq:          7,
					ClientID:     request.ClientID,
					MuxID:        request.MuxID,
					ReqID:        request.ReqID,
					ReplicaID:    id,
					Response:     response,
					ResultDigest: protocol.ComputeResultDigest(response),
				}
				reply.Signature = pbftcrypto.Sign(keyPair.PrivateKey, reply.SigningBytes())
				payload, marshalErr := json.Marshal(reply)
				if marshalErr == nil {
					replicaConn.Send(transport.Envelope{Type: protocol.MsgTypeReply, Payload: payload})
				}
			}
		}, nil)
		if err != nil {
			t.Fatalf("start replica %d server: %v", i, err)
		}
		servers[i] = server
		go server.Serve()
		host, portText, err := net.SplitHostPort(server.Addr())
		if err != nil {
			t.Fatalf("parse replica %d address: %v", i, err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			t.Fatalf("parse replica %d port: %v", i, err)
		}
		cfg.Replicas[i].Host = host
		cfg.Replicas[i].ClientPort = port
	}
	defer func() {
		for _, server := range servers {
			server.Stop()
		}
	}()

	client, err := NewClient(cfg, "quorum-test")
	if err != nil {
		t.Fatalf("create PBFT client: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	response, seq, _, err := client.ExecuteQuorum(ctx, "test-client", "quorum-test-req", app.AppRequest{
		Method: "POST",
		Path:   "/test",
	})
	if err != nil {
		t.Fatalf("ExecuteQuorum failed: %v", err)
	}
	if response.StatusCode != 201 || seq != 7 {
		t.Fatalf("ExecuteQuorum returned status=%d sequence=%d, want status=201 sequence=7", response.StatusCode, seq)
	}
}

func TestExecuteBroadcastsWhenPrimaryIsUnavailable(t *testing.T) {
	cfg, err := config.DefaultClusterConfig(4, "", 0, 0, 0)
	if err != nil {
		t.Fatalf("create config: %v", err)
	}
	cfg.ViewChangeTimeoutMs = 2000

	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve primary address: %v", err)
	}
	primaryHost, primaryPortText, err := net.SplitHostPort(reservation.Addr().String())
	if err != nil {
		t.Fatalf("parse primary address: %v", err)
	}
	if err := reservation.Close(); err != nil {
		t.Fatalf("release primary address: %v", err)
	}
	primaryPort, err := strconv.Atoi(primaryPortText)
	if err != nil {
		t.Fatalf("parse primary port: %v", err)
	}
	cfg.Replicas[0].Host = primaryHost
	cfg.Replicas[0].ClientPort = primaryPort

	var requestCounts [4]atomic.Int64
	servers := make([]*transport.Server, 0, 3)
	for replicaID := 1; replicaID < len(cfg.Replicas); replicaID++ {
		id := replicaID
		server, err := transport.NewServer("127.0.0.1:0", nil, func(conn *transport.Conn, env transport.Envelope) {
			if acknowledgeClientHello(conn, env) {
				return
			}
			if env.Type == protocol.MsgTypeRequest {
				requestCounts[id].Add(1)
			}
		}, nil)
		if err != nil {
			for _, started := range servers {
				started.Stop()
			}
			t.Fatalf("start replica %d server: %v", replicaID, err)
		}
		servers = append(servers, server)
		go server.Serve()

		host, portText, err := net.SplitHostPort(server.Addr())
		if err != nil {
			t.Fatalf("parse replica %d address: %v", replicaID, err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			t.Fatalf("parse replica %d port: %v", replicaID, err)
		}
		cfg.Replicas[replicaID].Host = host
		cfg.Replicas[replicaID].ClientPort = port
	}
	defer func() {
		for _, server := range servers {
			server.Stop()
		}
	}()

	client, err := NewClient(cfg, "fallback-test")
	if err != nil {
		t.Fatalf("create PBFT client: %v", err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_, _, err = client.Execute(ctx, "test-client", "fallback-test-req", app.AppRequest{
		Method: "POST",
		Path:   "/test",
	})
	if err == nil {
		t.Fatal("Execute succeeded without receiving a reply")
	}

	for replicaID := 1; replicaID < len(requestCounts); replicaID++ {
		if got := requestCounts[replicaID].Load(); got != 1 {
			t.Fatalf("backup %d got %d requests, want one fallback broadcast", replicaID, got)
		}
	}
}

func acknowledgeClientHello(conn *transport.Conn, env transport.Envelope) bool {
	if env.Type != protocol.MsgTypeClientHello {
		return false
	}
	var hello protocol.ClientHello
	if json.Unmarshal(env.Payload, &hello) != nil || hello.MuxID == "" {
		return true
	}
	payload, err := json.Marshal(protocol.ClientReady{MuxID: hello.MuxID})
	if err == nil {
		conn.Send(transport.Envelope{Type: protocol.MsgTypeClientReady, Payload: payload})
	}
	return true
}
