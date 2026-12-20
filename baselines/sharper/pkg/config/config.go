package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// ReplicaConfig describes one replica in the flattened network-cluster topology.
type ReplicaConfig struct {
	ID         int    `json:"id"`
	ShardID    int    `json:"shard_id"`
	LocalID    int    `json:"local_id"`
	Name       string `json:"name"`
	Host       string `json:"host"`
	P2PPort    int    `json:"p2p_port"`
	ClientPort int    `json:"client_port"`
	HTTPPort   int    `json:"http_port"`
	PublicKey  string `json:"public_key,omitempty"`
}

func (r ReplicaConfig) P2PAddr() string    { return fmt.Sprintf("%s:%d", r.Host, r.P2PPort) }
func (r ReplicaConfig) ClientAddr() string { return fmt.Sprintf("%s:%d", r.Host, r.ClientPort) }
func (r ReplicaConfig) HTTPAddr() string   { return fmt.Sprintf("%s:%d", r.Host, r.HTTPPort) }

// ClusterConfig defines S independent committees with n_i=3f_i+1 replicas each.
type ClusterConfig struct {
	ClusterName         string          `json:"cluster_name"`
	NumShards           int             `json:"num_shards"`
	NodesPerShard       int             `json:"nodes_per_shard"`
	FPerShard           int             `json:"f_per_shard"`
	ConflictTimeoutMs   int             `json:"conflict_timeout_ms"`
	ViewChangeTimeoutMs int             `json:"view_change_timeout_ms"`
	RequestTimeoutMs    int             `json:"request_timeout_ms"`
	ConflictMode        string          `json:"conflict_mode"`
	Replicas            []ReplicaConfig `json:"replicas"`
}

// Validate checks the topology and fills documented defaults for optional settings.
func (c *ClusterConfig) Validate() error {
	if c.NumShards < 1 {
		return fmt.Errorf("num_shards must be >= 1, got %d", c.NumShards)
	}
	if c.NodesPerShard < 4 || (c.NodesPerShard-1)%3 != 0 {
		return fmt.Errorf("nodes_per_shard must satisfy n=3f+1 and be >= 4, got %d", c.NodesPerShard)
	}
	expectedF := (c.NodesPerShard - 1) / 3
	if c.FPerShard == 0 {
		c.FPerShard = expectedF
	} else if c.FPerShard != expectedF {
		return fmt.Errorf("f_per_shard must be %d for %d replicas, got %d", expectedF, c.NodesPerShard, c.FPerShard)
	}
	if c.ClusterName == "" {
		c.ClusterName = "sharper-baseline"
	}
	if c.ConflictTimeoutMs <= 0 {
		c.ConflictTimeoutMs = 500
	}
	if c.ViewChangeTimeoutMs <= 0 {
		c.ViewChangeTimeoutMs = 5000
	}
	if c.RequestTimeoutMs <= 0 {
		c.RequestTimeoutMs = 10000
	}
	if c.ConflictMode == "" {
		c.ConflictMode = "standard"
	}
	if c.ConflictMode != "standard" && c.ConflictMode != "super" {
		return fmt.Errorf("conflict_mode must be standard or super, got %q", c.ConflictMode)
	}
	total := c.NumShards * c.NodesPerShard
	if len(c.Replicas) != total {
		return fmt.Errorf("replica count must be %d (num_shards * nodes_per_shard), got %d", total, len(c.Replicas))
	}
	seen := make(map[int]bool, total)
	seenAddr := make(map[string]string, total*3)
	for _, r := range c.Replicas {
		if r.ID < 0 || r.ID >= total {
			return fmt.Errorf("replica id %d outside [0,%d)", r.ID, total)
		}
		if seen[r.ID] {
			return fmt.Errorf("duplicate replica id %d", r.ID)
		}
		seen[r.ID] = true
		wantShard, wantLocal := r.ID/c.NodesPerShard, r.ID%c.NodesPerShard
		if r.ShardID != wantShard || r.LocalID != wantLocal {
			return fmt.Errorf("replica %d must be shard %d local id %d, got shard %d local id %d", r.ID, wantShard, wantLocal, r.ShardID, r.LocalID)
		}
		if r.Host == "" || r.P2PPort < 1 || r.P2PPort > 65535 || r.ClientPort < 1 || r.ClientPort > 65535 || r.HTTPPort < 1 || r.HTTPPort > 65535 {
			return fmt.Errorf("replica %d must define host and positive P2P, client, and HTTP ports", r.ID)
		}
		for service, addr := range map[string]string{"p2p": r.P2PAddr(), "client": r.ClientAddr(), "http": r.HTTPAddr()} {
			if prior, exists := seenAddr[addr]; exists {
				return fmt.Errorf("replica %d %s and %s share address %s", r.ID, service, prior, addr)
			}
			seenAddr[addr] = fmt.Sprintf("replica %d %s", r.ID, service)
		}
	}
	for id := 0; id < total; id++ {
		if !seen[id] {
			return fmt.Errorf("missing replica id %d", id)
		}
	}
	return nil
}

// ReplicasInShard returns that shard's replicas ordered by local ID.
func (c *ClusterConfig) ReplicasInShard(shardID int) []ReplicaConfig {
	result := make([]ReplicaConfig, 0, c.NodesPerShard)
	for _, r := range c.Replicas {
		if r.ShardID == shardID {
			result = append(result, r)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].LocalID < result[j].LocalID })
	return result
}

func (c *ClusterConfig) GetReplica(globalID int) (ReplicaConfig, bool) {
	if globalID < 0 || globalID >= c.NumShards*c.NodesPerShard {
		return ReplicaConfig{}, false
	}
	for _, r := range c.Replicas {
		if r.ID == globalID {
			return r, true
		}
	}
	return ReplicaConfig{}, false
}

func (c *ClusterConfig) ReplicaByID(globalID int) (ReplicaConfig, bool) { return c.GetReplica(globalID) }

func (c *ClusterConfig) GetReplicaMust(globalID int) ReplicaConfig {
	r, _ := c.GetReplica(globalID)
	return r
}

// PrimaryGlobalID maps a shard-local view to the shard's primary replica ID.
func (c *ClusterConfig) PrimaryGlobalID(shardID int, view uint64) int {
	if c.NodesPerShard <= 0 || shardID < 0 || shardID >= c.NumShards {
		return -1
	}
	return shardID*c.NodesPerShard + int(view%uint64(c.NodesPerShard))
}

func (c *ClusterConfig) PrimaryForView(shardID int, view uint64) ReplicaConfig {
	r, _ := c.GetReplica(c.PrimaryGlobalID(shardID, view))
	return r
}

func (c *ClusterConfig) PrepareQuorum() int { return 2*c.FPerShard + 1 }
func (c *ClusterConfig) CommitQuorum() int  { return 2*c.FPerShard + 1 }
func (c *ClusterConfig) ReplyQuorum(shardID int) int {
	if shardID < 0 || shardID >= c.NumShards {
		return 0
	}
	return c.FPerShard + 1
}

// DefaultClusterConfig creates S committees with flattened global IDs and non-conflicting ports.
func DefaultClusterConfig(numShards, nodesPerShard, baseP2PPort, baseClientPort, baseHTTPPort int) *ClusterConfig {
	if baseP2PPort == 0 {
		baseP2PPort = 24000
	}
	if baseClientPort == 0 {
		baseClientPort = 25000
	}
	if baseHTTPPort == 0 {
		baseHTTPPort = 26000
	}
	if numShards < 1 || nodesPerShard < 1 {
		return &ClusterConfig{NumShards: numShards, NodesPerShard: nodesPerShard}
	}
	cfg := &ClusterConfig{
		ClusterName:         "sharper-baseline",
		NumShards:           numShards,
		NodesPerShard:       nodesPerShard,
		FPerShard:           (nodesPerShard - 1) / 3,
		ConflictTimeoutMs:   500,
		ViewChangeTimeoutMs: 5000,
		RequestTimeoutMs:    10000,
		ConflictMode:        "standard",
		Replicas:            make([]ReplicaConfig, 0, numShards*nodesPerShard),
	}
	for shard := 0; shard < numShards; shard++ {
		for local := 0; local < nodesPerShard; local++ {
			id := shard*nodesPerShard + local
			cfg.Replicas = append(cfg.Replicas, ReplicaConfig{
				ID: id, ShardID: shard, LocalID: local,
				Name: fmt.Sprintf("sharper-shard%d-node%d", shard, local), Host: "127.0.0.1",
				P2PPort: baseP2PPort + id, ClientPort: baseClientPort + id, HTTPPort: baseHTTPPort + id,
			})
		}
	}
	return cfg
}

func LoadClusterConfig(path string) (*ClusterConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cluster config %s: %w", path, err)
	}
	var cfg ClusterConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse cluster config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func SaveClusterConfig(path string, cfg *ClusterConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal cluster config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("create cluster config directory: %w", err)
	}
	return os.WriteFile(path, data, 0644)
}
