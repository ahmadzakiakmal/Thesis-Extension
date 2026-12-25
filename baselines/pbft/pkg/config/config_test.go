package config

import "testing"

func TestReplyQuorumAndAllReplicaCompletionAreSeparate(t *testing.T) {
	cfg, err := DefaultClusterConfig(36, "", 11000, 12000, 13000)
	if err != nil {
		t.Fatalf("create cluster config: %v", err)
	}
	if got, want := cfg.ReplyQuorum(), cfg.QuorumSize(); got != want {
		t.Fatalf("default reply quorum = %d, want safety quorum = %d", got, want)
	}

	cfg.WaitForAllReplies = true
	if got, want := cfg.ReplyQuorum(), cfg.QuorumSize(); got != want {
		t.Fatalf("all-replica result quorum = %d, want safety quorum = %d", got, want)
	}
}
