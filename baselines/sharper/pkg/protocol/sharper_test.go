package protocol_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/protocol"
)

type testCluster struct {
	cfg    *config.ClusterConfig
	nodes  []*protocol.Node
	stores []*app.Store
}

func startTestCluster(t *testing.T, shards, nodesPerShard int, viewTimeoutMs ...int) *testCluster {
	t.Helper()
	cfg := config.DefaultClusterConfig(shards, nodesPerShard, 0, 0, 0)
	cfg.ConflictTimeoutMs = 100
	cfg.ViewChangeTimeoutMs = 400
	if len(viewTimeoutMs) > 0 { cfg.ViewChangeTimeoutMs = viewTimeoutMs[0] }
	cfg.RequestTimeoutMs = 8000

	total := shards * nodesPerShard
	reserved := make([]net.Listener, 0, total*3)
	ports := make([]int, total*3)
	for i := range ports {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil { t.Fatalf("reserve test port: %v", err) }
		reserved = append(reserved, listener)
		ports[i] = listener.Addr().(*net.TCPAddr).Port
	}
	for i := range reserved { _ = reserved[i].Close() }
	for id := 0; id < total; id++ {
		cfg.Replicas[id].P2PPort = ports[id]
		cfg.Replicas[id].ClientPort = ports[total+id]
		cfg.Replicas[id].HTTPPort = ports[2*total+id]
	}
	if err := cfg.Validate(); err != nil { t.Fatalf("validate test config: %v", err) }

	cluster := &testCluster{cfg: cfg, nodes: make([]*protocol.Node, total), stores: make([]*app.Store, total)}
	for id := 0; id < total; id++ {
		store, err := app.OpenStore(filepath.Join(t.TempDir(), fmt.Sprintf("replica-%d.db", id)), true)
		if err != nil { t.Fatalf("open store %d: %v", id, err) }
		cluster.stores[id] = store
		node, err := protocol.NewNode(id, cfg, app.NewStateMachine(store), cfg.Replicas[id].P2PAddr(), cfg.Replicas[id].ClientAddr())
		if err != nil { t.Fatalf("create node %d: %v", id, err) }
		cluster.nodes[id] = node
	}
	for _, node := range cluster.nodes { node.Start() }
	t.Cleanup(func() {
		for _, node := range cluster.nodes { node.Stop() }
		for _, store := range cluster.stores { _ = store.Close() }
	})
	return cluster
}

func (c *testCluster) newClient(t *testing.T, name string) *client.Client {
	t.Helper()
	cli, err := client.NewClient(c.cfg, name)
	if err != nil { t.Fatalf("create test client: %v", err) }
	t.Cleanup(cli.Close)
	return cli
}

func TestClusterConfigValidation(t *testing.T) {
	for _, shards := range []int{2, 3, 4} {
		for _, nodes := range []int{4, 7} {
			t.Run(fmt.Sprintf("S%d_n%d", shards, nodes), func(t *testing.T) {
				cfg := config.DefaultClusterConfig(shards, nodes, 0, 0, 0)
				if err := cfg.Validate(); err != nil { t.Fatalf("valid configuration rejected: %v", err) }
				if cfg.FPerShard != (nodes-1)/3 { t.Fatalf("wrong f_i: got %d", cfg.FPerShard) }
				for shard := 0; shard < shards; shard++ {
					if got := len(cfg.ReplicasInShard(shard)); got != nodes { t.Fatalf("shard %d has %d replicas, want %d", shard, got, nodes) }
				}
			})
		}
	}
	bad := config.DefaultClusterConfig(2, 5, 0, 0, 0)
	if err := bad.Validate(); err == nil { t.Fatal("accepted a committee size that is not 3f+1") }
}

func TestIntraShardWorkflowsRunInParallel(t *testing.T) {
	cluster := startTestCluster(t, 2, 4)
	cli := cluster.newClient(t, "parallel-workflows")
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for shard := 0; shard < 2; shard++ {
		shard := shard
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := cli.ExecuteWorkflow(ctx, fmt.Sprintf("intra-client-%d", shard), fmt.Sprintf("intra-%d", shard), "PKG-001", "sig_acme_electronics_001", []int{shard})
			errCh <- err
		}()
	}
	wg.Wait(); close(errCh)
	for err := range errCh { if err != nil { t.Fatal(err) } }
	for _, shard := range []int{0, 1} {
		id := expectedSessionID(fmt.Sprintf("intra-client-%d", shard), fmt.Sprintf("intra-%d-step1-start", shard))
		session, err := cluster.stores[shard*4].GetSession(id)
		if err != nil || session.Status != "committed" { t.Fatalf("shard %d workflow state missing or incomplete: %v", shard, err) }
		stats, err := cluster.stores[shard*4].GetStorageStats()
		if err != nil || stats.LogicalStateBytes <= 0 || stats.DiskBytes <= 0 { t.Fatalf("shard %d storage stats invalid: %+v %v", shard, stats, err) }
	}
}

func TestCrossShardWorkflowReplicatesIdenticalState(t *testing.T) {
	for _, shards := range []int{2, 3, 4} {
		t.Run(fmt.Sprintf("S%d", shards), func(t *testing.T) {
			cluster := startTestCluster(t, shards, 4)
			cli := cluster.newClient(t, fmt.Sprintf("cross-workflow-%d", shards))
			clientID, prefix := fmt.Sprintf("cross-client-%d", shards), fmt.Sprintf("cross-%d", shards)
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			steps, err := cli.ExecuteWorkflow(ctx, clientID, prefix, "PKG-001", "sig_acme_electronics_001", []int{0, 1})
			if err != nil { t.Fatal(err) }
			if len(steps) != 6 { t.Fatalf("got %d workflow steps, want 6", len(steps)) }
			sessionID := expectedSessionID(clientID, prefix+"-step1-start")
			var canonical []byte
			for _, shard := range []int{0, 1} {
				for local := 0; local < 4; local++ {
					store := cluster.stores[shard*4+local]
					session, err := store.GetSession(sessionID)
					if err != nil || session.Status != "committed" { t.Fatalf("shard %d replica %d did not commit: %v", shard, local, err) }
					state, _ := json.Marshal(session)
					if canonical == nil { canonical = state } else if string(state) != string(canonical) { t.Fatalf("replica state differs in shard %d replica %d", shard, local) }
					stats, err := store.GetStorageStats()
					if err != nil || stats.TxLogCount != 6 { t.Fatalf("unexpected tx-log count at shard %d replica %d: %+v %v", shard, local, stats, err) }
				}
			}
			for shard := 2; shard < shards; shard++ {
				if _, err := cluster.stores[shard*4].GetSession(sessionID); err == nil { t.Fatalf("uninvolved shard %d stored cross-shard session", shard) }
				stats, _ := cluster.stores[shard*4].GetStorageStats()
				if stats.TxLogCount != 0 { t.Fatalf("uninvolved shard %d stored transaction log entries", shard) }
			}
		})
	}
}

func TestCrossShardDeadlockResolutionUsesCommonOrder(t *testing.T) {
	cluster := startTestCluster(t, 2, 4, 2000)
	cli := cluster.newClient(t, "deadlock-clients")
	type result struct { id string; err error }
	results := make(chan result, 2)
	for _, request := range []struct{ id string; targets []int }{{"from-zero", []int{0, 1}}, {"from-one", []int{1, 0}}} {
		request := request
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, _, err := cli.Execute(ctx, "deadlock-client", request.id, request.targets, app.AppRequest{Method: "GET", Path: "/info"})
			results <- result{id: request.id, err: err}
		}()
	}
	var requestErrors []string
	for i := 0; i < 2; i++ {
		if r := <-results; r.err != nil {
			requestErrors = append(requestErrors, fmt.Sprintf("request %s did not commit: %v", r.id, r.err))
		}
	}
	if len(requestErrors) > 0 {
		for _, node := range cluster.nodes {
			status := node.Status()
			t.Logf("replica=%d shard=%d view=%d next_seq=%d last_exec_seq=%d in_view_change=%t storage=%+v",
				status.ReplicaID, status.ShardID, status.View, status.NextSeq, status.LastExecSeq, status.InViewChange, status.Storage)
		}
		t.Fatalf("cross-shard requests failed: %v", requestErrors)
	}
	orders := make([][]string, 2)
	for i, replicaID := range []int{0, 4} {
		entries, err := cluster.stores[replicaID].TxLogEntries()
		if err != nil { t.Fatal(err) }
		for _, e := range entries { if e.ClientID == "deadlock-client" { orders[i] = append(orders[i], e.ReqID) } }
		if len(orders[i]) != 2 { t.Fatalf("replica %d has %d conflicting requests in its ledger, want 2", replicaID, len(orders[i])) }
	}
	if orders[0][0] != orders[1][0] || orders[0][1] != orders[1][1] { t.Fatalf("shards committed different orders: %v and %v", orders[0], orders[1]) }
}

func TestMixedWorkflowsAtConcurrency20(t *testing.T) {
	cluster := startTestCluster(t, 2, 4, 120000)
	clients := make([]*client.Client, 4)
	for i := range clients { clients[i] = cluster.newClient(t, fmt.Sprintf("stress-mux-%d", i)) }
	const workflowCount = 20
	jobs := make(chan int, workflowCount)
	for i := 0; i < workflowCount; i++ { jobs <- i }
	close(jobs)
	var workers sync.WaitGroup
	errCh := make(chan error, workflowCount)
	for worker := 0; worker < workflowCount; worker++ {
		workers.Add(1)
		go func(worker int) {
			defer workers.Done()
			cli := clients[worker%len(clients)]
			for i := range jobs {
				initiator := i % 2
				targets := []int{initiator}
				if i < 2 { targets = []int{initiator, (initiator+1)%2} }
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				_, err := cli.ExecuteWorkflow(ctx, fmt.Sprintf("stress-client-%d", worker), fmt.Sprintf("stress-%03d", i), "PKG-001", "sig_acme_electronics_001", targets)
				cancel()
				if err != nil { errCh <- fmt.Errorf("workflow %d: %w", i, err); return }
			}
		}(worker)
	}
	workers.Wait(); close(errCh)
	for err := range errCh { t.Error(err) }
	if t.Failed() {
		for _, node := range cluster.nodes {
			status := node.Status()
			t.Logf("replica=%d shard=%d view=%d next_seq=%d last_exec_seq=%d in_view_change=%t storage=%+v",
				status.ReplicaID, status.ShardID, status.View, status.NextSeq, status.LastExecSeq, status.InViewChange, status.Storage)
		}
	}
}

func TestNetworkMetricsSeparateIntraAndCrossShardTraffic(t *testing.T) {
	cluster := startTestCluster(t, 2, 4)
	cli := cluster.newClient(t, "metrics-client")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, _, err := cli.Execute(ctx, "metrics", "intra", []int{0}, app.AppRequest{Method: "GET", Path: "/info"}); err != nil { t.Fatal(err) }
	if _, _, err := cli.Execute(ctx, "metrics", "cross", []int{0, 1}, app.AppRequest{Method: "GET", Path: "/info"}); err != nil { t.Fatal(err) }
	if got := cluster.nodes[0].Status().Network; got.IntraShardBytes <= 0 || got.CrossShardBytes <= 0 { t.Fatalf("initiator metrics missing traffic: %+v", got) }
	if got := cluster.nodes[4].Status().Network; got.CrossShardBytes <= 0 { t.Fatalf("remote shard metrics missing cross-shard traffic: %+v", got) }
}

func TestByzantineFaultsPreserveReplyQuorumAndChangeLocalView(t *testing.T) {
	for _, mode := range []protocol.FaultBehavior{protocol.FaultSilent, protocol.FaultCorruptReply, protocol.FaultEquivocate} {
		t.Run(string(mode), func(t *testing.T) {
			cluster := startTestCluster(t, 2, 4)
			cluster.nodes[0].SetFaultMode(mode)
			cli := cluster.newClient(t, "fault-client-"+string(mode))
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			response, _, err := cli.Execute(ctx, "fault-client", "fault-request", []int{0}, app.AppRequest{Method: "GET", Path: "/info"})
			if err != nil { t.Fatalf("honest reply quorum did not complete: %v", err) }
			if response.StatusCode != 200 { t.Fatalf("unexpected response status %d", response.StatusCode) }
			if mode == protocol.FaultSilent || mode == protocol.FaultEquivocate {
				if cluster.nodes[1].Status().View == 0 { t.Fatalf("fault mode %s did not trigger a shard-local view change", mode) }
			}
		})
	}
}

func TestCrossShardPrimaryFailureDoesNotStopUninvolvedShard(t *testing.T) {
	cluster := startTestCluster(t, 3, 4)
	cluster.nodes[4].SetFaultMode(protocol.FaultSilent)
	cli := cluster.newClient(t, "remote-primary-failure")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if _, _, err := cli.Execute(ctx, "remote-failure", "cross-request", []int{0, 1}, app.AppRequest{Method: "GET", Path: "/info"}); err != nil { t.Fatal(err) }
	for local := 0; local < 4; local++ {
		if got := cluster.nodes[8+local].Status().View; got != 0 { t.Fatalf("uninvolved shard entered view %d", got) }
	}
}

func expectedSessionID(clientID, reqID string) string {
	return "SES-" + crypto.HashBytes([]byte(fmt.Sprintf("%s|%s|session", clientID, reqID)))[:8]
}

