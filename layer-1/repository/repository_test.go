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

func TestBuildShardSeedSupportsTwentyL2Shards(t *testing.T) {
	shards := buildShardSeed(20)
	if len(shards) != 20 {
		t.Fatalf("got %d seeded shards, want 20", len(shards))
	}
	if shards[19].ShardID != "shard-t" || shards[19].ClientGroup != "group-t" || shards[19].L2NodeID != "l2-node-t" || shards[19].L2Endpoint != "http://l2-shard-t:7000" {
		t.Fatalf("unexpected twentieth shard seed: %+v", shards[19])
	}
}

func TestBuildShardSeedSupportsFiftyTwoL2Shards(t *testing.T) {
	shards := buildShardSeed(52)
	if len(shards) != 52 {
		t.Fatalf("got %d seeded shards, want 52", len(shards))
	}
	if shards[26].ShardID != "shard-aa" || shards[26].ClientGroup != "group-aa" || shards[26].L2NodeID != "l2-node-aa" || shards[26].L2Endpoint != "http://l2-shard-aa:7000" {
		t.Fatalf("unexpected twenty-seventh shard seed: %+v", shards[26])
	}
	if shards[51].ShardID != "shard-az" || shards[51].ClientGroup != "group-az" || shards[51].L2NodeID != "l2-node-az" || shards[51].L2Endpoint != "http://l2-shard-az:7000" {
		t.Fatalf("unexpected fifty-second shard seed: %+v", shards[51])
	}
}

func TestConfiguredL2ShardCountAllowsFiftyTwo(t *testing.T) {
	t.Setenv("L1_SHARD_COUNT", "52")
	if got := configuredL2ShardCount(); got != 52 {
		t.Fatalf("configured L2 shard count = %d, want 52", got)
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

func TestBuildOperatorSeedSupportsFiftyTwoL2Shards(t *testing.T) {
	operators := buildOperatorSeed(52)
	if len(operators) != 104 {
		t.Fatalf("got %d operators for 52 shards, want 104", len(operators))
	}
	if last := operators[103]; last.ID != "OPR-104" || last.ShardID != "shard-az" {
		t.Fatalf("unexpected operator seed for final shard: %+v", last)
	}
}
