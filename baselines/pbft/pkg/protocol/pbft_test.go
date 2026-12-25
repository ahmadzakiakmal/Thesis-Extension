package protocol_test

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/protocol"
)

func reserveFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startTestCluster(t *testing.T, n int, viewTimeoutMs int) (*config.ClusterConfig, []*protocol.Node, []*app.Store, func()) {
	t.Helper()
	cfg, err := config.DefaultClusterConfig(n, "", 11000, 12000, 13000)
	if err != nil {
		t.Fatalf("DefaultClusterConfig(%d): %v", n, err)
	}
	if viewTimeoutMs > 0 {
		cfg.ViewChangeTimeoutMs = viewTimeoutMs
	}
	for i := 0; i < n; i++ {
		cfg.Replicas[i].P2PPort = reserveFreePort(t)
		cfg.Replicas[i].ClientPort = reserveFreePort(t)
		cfg.Replicas[i].HTTPPort = reserveFreePort(t)
	}

	tmpDir := t.TempDir()
	nodes := make([]*protocol.Node, n)
	stores := make([]*app.Store, n)

	for i := 0; i < n; i++ {
		dbPath := filepath.Join(tmpDir, fmt.Sprintf("node%d", i), "state.db")
		store, err := app.OpenStore(dbPath, true)
		if err != nil {
			t.Fatalf("OpenStore(%d): %v", i, err)
		}
		stores[i] = store

		sm := app.NewStateMachine(store)
		r := cfg.Replicas[i]
		node, err := protocol.NewNode(i, cfg, sm, r.P2PAddr(), r.ClientAddr())
		if err != nil {
			t.Fatalf("NewNode(%d): %v", i, err)
		}
		node.Start()
		nodes[i] = node
	}

	// Give peer meshes a brief moment to settle.
	time.Sleep(100 * time.Millisecond)

	cleanup := func() {
		for _, node := range nodes {
			if node != nil {
				node.Stop()
			}
		}
		for _, st := range stores {
			if st != nil {
				_ = st.Close()
			}
		}
	}
	return cfg, nodes, stores, cleanup
}

func TestClusterSizeValidation(t *testing.T) {
	for _, n := range config.SupportedClusterSizes {
		if err := config.ValidateClusterSize(n); err != nil {
			t.Errorf("expected n=%d to be valid, got error: %v", n, err)
		}
	}
	for _, invalid := range []int{0, 1, 2, 3} {
		if err := config.ValidateClusterSize(invalid); err == nil {
			t.Errorf("expected n=%d to fail validation", invalid)
		}
	}
}

func TestPBFTQuorumsForBenchmarkScenarioSizes(t *testing.T) {
	for _, n := range []int{8, 12, 16, 20, 24, 28, 36, 40, 48, 56} {
		cfg, err := config.DefaultClusterConfig(n, "", 0, 0, 0)
		if err != nil {
			t.Fatalf("DefaultClusterConfig(%d): %v", n, err)
		}
		faults := (n - 1) / 3
		quorum := (n+faults)/2 + 1
		if cfg.F != faults || cfg.PrepareQuorum() != quorum-1 || cfg.CommitQuorum() != quorum || cfg.ReplyQuorum() != quorum || 2*quorum-n <= faults {
			t.Errorf("n=%d has f=%d prepare=%d commit=%d reply=%d, want f=%d prepare=%d commit=%d reply=%d with 2q-n>f",
				n, cfg.F, cfg.PrepareQuorum(), cfg.CommitQuorum(), cfg.ReplyQuorum(), faults, quorum-1, quorum, quorum)
		}
	}
}

func TestPBFTFullWorkflowAndStorageStats(t *testing.T) {
	cfg, nodes, stores, cleanup := startTestCluster(t, 4, 2000)
	defer cleanup()

	cli, err := client.NewClient(cfg, "test-workflow-mux")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	steps, err := cli.ExecuteWorkflow(ctx, "client-1", "iter001", "PKG-001", "sig_acme_electronics_001")
	if err != nil {
		t.Fatalf("ExecuteWorkflow failed: %v", err)
	}
	if len(steps) != 6 {
		t.Fatalf("expected 6 workflow steps, got %d", len(steps))
	}
	for _, st := range steps {
		if !st.Success {
			t.Errorf("step %s did not succeed", st.Step)
		}
		if st.Latency <= 0 {
			t.Errorf("step %s recorded non-positive latency: %v", st.Step, st.Latency)
		}
	}

	// Verify all replicas executed all 6 requests and have identical logical storage metrics.
	var firstLogical int64
	for i, node := range nodes {
		st := node.Status()
		if st.LastExecSeq != 6 {
			t.Errorf("node %d last_exec_seq=%d, want 6", i, st.LastExecSeq)
		}
		if st.LastPersistedSeq != 6 {
			t.Errorf("node %d last_persisted_seq=%d, want 6", i, st.LastPersistedSeq)
		}
		storageStats, err := stores[i].GetStorageStats()
		if err != nil {
			t.Fatalf("GetStorageStats(%d): %v", i, err)
		}
		if storageStats.LogicalStateBytes <= 0 || storageStats.DiskBytes <= 0 {
			t.Errorf("node %d expected positive storage metrics, got %+v", i, storageStats)
		}
		if i == 0 {
			firstLogical = storageStats.LogicalStateBytes
		} else if storageStats.LogicalStateBytes != firstLogical {
			t.Errorf("node %d logical_state_bytes=%d differs from node 0 (%d)", i, storageStats.LogicalStateBytes, firstLogical)
		}
	}
}

func TestPBFTN36FullWorkflowWaitsForEveryReplicaPersistence(t *testing.T) {
	cfg, nodes, stores, cleanup := startTestCluster(t, 36, 30000)
	defer cleanup()
	cfg.WaitForAllReplies = true

	cli, err := client.NewClient(cfg, "test-n36-all-replies-mux")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	steps, err := cli.ExecuteWorkflow(ctx, "n36-client", "n36-all-replies", "PKG-001", "sig_acme_electronics_001")
	if err != nil {
		t.Fatalf("ExecuteWorkflow with all-replica persistence barrier failed: %v", err)
	}
	if len(steps) != 6 {
		t.Fatalf("expected 6 workflow steps, got %d", len(steps))
	}

	for i, node := range nodes {
		if status := node.Status(); status.LastExecSeq != 6 || status.LastPersistedSeq != 6 {
			t.Errorf("node %d last_exec_seq=%d last_persisted_seq=%d, want both 6", i, status.LastExecSeq, status.LastPersistedSeq)
		}
		stats, err := stores[i].GetStorageStats()
		if err != nil {
			t.Fatalf("GetStorageStats(%d): %v", i, err)
		}
		if stats.TxLogCount != 6 {
			t.Errorf("node %d tx_log_count=%d, want 6", i, stats.TxLogCount)
		}
	}
}

func TestPBFTByzantineFaultTolerance(t *testing.T) {
	// n = 8 tolerates f = 2 Byzantine nodes and requires six matching replies.
	cfg, nodes, _, cleanup := startTestCluster(t, 8, 2000)
	defer cleanup()

	// Make f=2 replicas Byzantine: one silent, one sending corrupted reply digests.
	nodes[1].SetFaultMode(protocol.FaultSilent)
	nodes[2].SetFaultMode(protocol.FaultCorruptReply)

	cli, err := client.NewClient(cfg, "test-bft-mux")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	steps, err := cli.ExecuteWorkflow(ctx, "bft-client", "bft001", "PKG-001", "sig_acme_electronics_001")
	if err != nil {
		t.Fatalf("expected workflow to succeed with f=2 Byzantine faults on n=7, got: %v", err)
	}
	if len(steps) != 6 {
		t.Fatalf("expected 6 steps, got %d", len(steps))
	}

	// Introducing an (f+1)-th fault prevents reaching the six-reply quorum.
	nodes[3].SetFaultMode(protocol.FaultSilent)
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer shortCancel()

	_, _, err = cli.Execute(shortCtx, "bft-client", "bft-exceed-f", app.AppRequest{
		Method: "POST",
		Path:   "/session/start",
		Body:   `{"operator_id":"OPR-001"}`,
	})
	if err == nil {
		t.Fatalf("expected quorum timeout when f+1=3 replicas are faulty on n=8")
	}
}

func TestPBFTViewChangeOnPrimaryFailure(t *testing.T) {
	cfg, nodes, _, cleanup := startTestCluster(t, 4, 800)
	defer cleanup()

	cli, err := client.NewClient(cfg, "test-vc-mux")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	// Execute one request in view 0 first.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel1()
	resp1, _, err := cli.Execute(ctx1, "vc-client", "vc-req-1", app.AppRequest{
		Method: "POST",
		Path:   "/session/start",
		Body:   `{"operator_id":"OPR-001"}`,
	})
	if err != nil || resp1.StatusCode != 201 {
		t.Fatalf("initial request failed: status=%d err=%v", resp1.StatusCode, err)
	}

	// Silence primary (node 0). Remaining 3 nodes (1,2,3) should trigger view change to view 1.
	nodes[0].SetFaultMode(protocol.FaultSilent)

	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	resp2, _, err := cli.Execute(ctx2, "vc-client", "vc-req-2", app.AppRequest{
		Method: "POST",
		Path:   "/session/start",
		Body:   `{"operator_id":"OPR-001"}`,
	})
	if err != nil || resp2.StatusCode != 201 {
		t.Fatalf("post-view-change request failed: status=%d err=%v", resp2.StatusCode, err)
	}

	if st := nodes[1].Status(); st.View < 1 {
		t.Errorf("expected node 1 to advance to view >= 1, got view=%d", st.View)
	}
}

func TestPBFTConcurrentWorkflows(t *testing.T) {
	cfg, _, _, cleanup := startTestCluster(t, 4, 3000)
	defer cleanup()

	cli, err := client.NewClient(cfg, "test-conc-mux")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.Close()

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_, err := cli.ExecuteWorkflow(ctx, fmt.Sprintf("worker-%d", id), fmt.Sprintf("conc-%d", id), "PKG-001", "sig_acme_electronics_001")
			if err != nil {
				errCh <- fmt.Errorf("worker %d: %w", id, err)
			}
		}(w)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Error(err)
	}
}
