package repository

import "testing"

func TestBuildShardSeedSupportsSixL2Shards(t *testing.T) {
	shards := buildShardSeed(6)
	if len(shards) != 6 {
		t.Fatalf("got %d seeded shards, want 6", len(shards))
	}
	if shards[5].ShardID != "shard-f" || shards[5].ClientGroup != "group-f" || shards[5].L2NodeID != "l2-node-f" || shards[5].L2Endpoint != "http://l2-shard-f:7000" {
		t.Fatalf("unexpected sixth shard seed: %+v", shards[5])
	}
}

func TestBuildOperatorSeedMatchesConfiguredShardCount(t *testing.T) {
	operators := buildOperatorSeed(6)
	if len(operators) != 12 {
		t.Fatalf("got %d operators for six shards, want 12", len(operators))
	}
	if operators[10].ID != "OPR-011" || operators[10].ShardID != "shard-f" {
		t.Fatalf("unexpected operator seed for final shard: %+v", operators[10])
	}
}
