package protocol

import (
	"testing"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
)

func TestCheckpointDoesNotAdvanceWatermarkBeforeLocalExecution(t *testing.T) {
	cfg, err := config.DefaultClusterConfig(4, "", 0, 0, 0)
	if err != nil {
		t.Fatalf("DefaultClusterConfig: %v", err)
	}

	node := &Node{
		cfg:           cfg,
		lastExecSeq:   1,
		lowWatermark:  0,
		highWatermark: cfg.WatermarkWindow,
		logs:          make(map[seqKey]*logEntry),
		checkpoints: map[uint64]map[int]Checkpoint{
			2: {},
		},
		stableCps: make(map[uint64][]Checkpoint),
	}
	node.logs[seqKey{view: 0, seq: 2}] = &logEntry{view: 0, seq: 2}

	for replicaID := 0; replicaID < cfg.CommitQuorum(); replicaID++ {
		node.checkpoints[2][replicaID] = Checkpoint{
			Seq:         2,
			StateDigest: "state-at-seq-2",
			ReplicaID:   replicaID,
		}
	}

	node.mu.Lock()
	node.maybeAdvanceWatermarkLocked(2, "state-at-seq-2")
	node.mu.Unlock()

	if node.lowWatermark != 0 {
		t.Fatalf("watermark advanced to %d before local execution reached sequence 2", node.lowWatermark)
	}
	if _, exists := node.logs[seqKey{view: 0, seq: 2}]; !exists {
		t.Fatal("unexecuted committed log entry was pruned")
	}

	node.mu.Lock()
	node.lastExecSeq = 2
	node.maybeAdvanceWatermarkLocked(2, "state-at-seq-2")
	node.mu.Unlock()

	if node.lowWatermark != 2 {
		t.Fatalf("watermark=%d after local execution, want 2", node.lowWatermark)
	}
	if _, exists := node.logs[seqKey{view: 0, seq: 2}]; exists {
		t.Fatal("executed log entry remained after stable checkpoint")
	}
}
