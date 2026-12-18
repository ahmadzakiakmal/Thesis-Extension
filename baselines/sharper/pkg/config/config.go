package config

import (
	"fmt"
)

// ReplicaConfig contains metadata and network settings for a single replica node.
type ReplicaConfig struct {
	ID         int    `json:"id"`
	ShardID    int    `json:"shard_id"`
	LocalID    int    `json:"local_id"`
	Name       string `json:"name"`
	Host       string `json:"host"`
	P2PPort    int    `json:"p2p_port"`
	ClientPort int    `json:"client_port"`
	HTTPPort   int    `json:"http_port"`
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key,omitempty"`
}

// ClusterConfig holds global parameters and member replica definitions for SharPer.
type ClusterConfig struct {
	ClusterName         string          `json:"cluster_name"`
	NumShards           int             `json:"num_shards"`
	NodesPerShard       int             `json:"nodes_per_shard"`
	FPerShard           int             `json:"f_per_shard"`
	ConflictTimeoutMs   int             `json:"conflict_timeout_ms"`
	ViewChangeTimeoutMs int             `json:"view_change_timeout_ms"`
	RequestTimeoutMs    int             `json:"request_timeout_ms"`
	ConflictMode        string          `json:"conflict_mode"` // "standard" or "super"
	Replicas            []ReplicaConfig `json:"replicas"`
}

// Validate checks that the cluster configuration satisfies SharPer invariant n_i >= 3f_i + 1 per shard.
func (c *ClusterConfig) Validate() error {
	if c.NumShards < 1 {
		return fmt.Errorf("num_shards must be >= 1, got %d", c.NumShards)
	}
	if c.NodesPerShard < 4 {
		return fmt.Errorf("nodes_per_shard must be >= 4 (3f+1), got %d", c.NodesPerShard)
	}
	expectedF := (c.NodesPerShard - 1) / 3
	if c.FPerShard != expectedF {
		return fmt.Errorf("f_per_shard expected %d for %d nodes, got %d", expectedF, c.NodesPerShard, c.FPerShard)
	}
	expectedTotal := c.NumShards * c.NodesPerShard
	if len(c.Replicas) != expectedTotal {
		return fmt.Errorf("expected %d total replicas, got %d", expectedTotal, len(c.Replicas))
	}
	return nil
}

// ReplicasInShard returns all replicas belonging to shardID.
func (c *ClusterConfig) ReplicasInShard(shardID int) []ReplicaConfig {
	var result []ReplicaConfig
	for _, r := range c.Replicas {
		if r.ShardID == shardID {
			result = append(result, r)
		}
	}
	return result
}

// GetReplica returns the configuration of the replica with the given global ID.
func (c *ClusterConfig) GetReplica(globalID int) (ReplicaConfig, bool) {
	for _, r := range c.Replicas {
		if r.ID == globalID {
			return r, true
		}
	}
	return ReplicaConfig{}, false
}

// PrimaryGlobalID returns the global node ID of the primary for shardID in view.
// In SharPer, replica local_id = view % NodesPerShard in that shard.
func (c *ClusterConfig) PrimaryGlobalID(shardID int, view uint64) int {
	localID := int(view % uint64(c.NodesPerShard))
	return shardID*c.NodesPerShard + localID
}

// PrimaryForView returns the ReplicaConfig of the primary for shardID in view.
func (c *ClusterConfig) PrimaryForView(shardID int, view uint64) ReplicaConfig {
	gid := c.PrimaryGlobalID(shardID, view)
	r, _ := c.GetReplica(gid)
	return r
}

// PrepareQuorum returns the 2f+1 prepare quorum size per shard.
func (c *ClusterConfig) PrepareQuorum(shardID int) int {
	return 2*c.FPerShard + 1
}

// CommitQuorum returns the 2f+1 commit quorum size per shard.
func (c *ClusterConfig) CommitQuorum(shardID int) int {
	return 2*c.FPerShard + 1
}

// ReplyQuorum returns the f+1 reply quorum size per shard for clients.
func (c *ClusterConfig) ReplyQuorum(shardID int) int {
	return c.FPerShard + 1
}

// DefaultClusterConfig constructs a default S-shard x n_i cluster configuration.
func DefaultClusterConfig(numShards, nodesPerShard int, baseP2PPort, baseClientPort, baseHTTPPort int) *ClusterConfig {
	fPerShard := (nodesPerShard - 1) / 3
	cfg := &ClusterConfig{
		ClusterName:         "sharper-baseline",
		NumShards:           numShards,
		NodesPerShard:       nodesPerShard,
		FPerShard:           fPerShard,
		ConflictTimeoutMs:   500,
		ViewChangeTimeoutMs: 5000,
		RequestTimeoutMs:    10000,
		ConflictMode:        "standard",
		Replicas:            make([]ReplicaConfig, 0, numShards*nodesPerShard),
	}

	for s := 0; s < numShards; s++ {
		for l := 0; l < nodesPerShard; l++ {
			gid := s*nodesPerShard + l
			r := ReplicaConfig{
				ID:         gid,
				ShardID:    s,
				LocalID:    l,
				Name:       fmt.Sprintf("sharper-shard%d-node%d", s, l),
				Host:       "127.0.0.1",
				P2PPort:    baseP2PPort + gid,
				ClientPort: baseClientPort + gid,
				HTTPPort:   baseHTTPPort + gid,
			}
			cfg.Replicas = append(cfg.Replicas, r)
		}
	}
	return cfg
}
