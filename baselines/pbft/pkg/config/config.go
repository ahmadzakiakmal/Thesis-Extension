package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// SupportedClusterSizes lists standard PBFT sizes and end-to-end benchmark sizes.
var SupportedClusterSizes = []int{4, 7, 8, 10, 12, 13, 16, 19, 20, 24, 28, 36, 40, 48, 56}

// ReplicaConfig holds network and identity details for one PBFT replica.
type ReplicaConfig struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Host       string `json:"host"`
	P2PPort    int    `json:"p2p_port"`
	ClientPort int    `json:"client_port"`
	HTTPPort   int    `json:"http_port"`
	PublicKey  string `json:"public_key,omitempty"`
}

// P2PAddr returns the host:port address used for replica-to-replica PBFT messages.
func (r ReplicaConfig) P2PAddr() string {
	return fmt.Sprintf("%s:%d", r.Host, r.P2PPort)
}

// ClientAddr returns the host:port address used by clients to submit requests.
func (r ReplicaConfig) ClientAddr() string {
	return fmt.Sprintf("%s:%d", r.Host, r.ClientPort)
}

// HTTPAddr returns the host:port address for health/metrics HTTP endpoints.
func (r ReplicaConfig) HTTPAddr() string {
	return fmt.Sprintf("%s:%d", r.Host, r.HTTPPort)
}

// ClusterConfig defines the full PBFT cluster topology and protocol parameters.
type ClusterConfig struct {
	ClusterName         string          `json:"cluster_name"`
	N                   int             `json:"n"`
	F                   int             `json:"f"`
	CheckpointInterval  uint64          `json:"checkpoint_interval"`
	WatermarkWindow     uint64          `json:"watermark_window"`
	ViewChangeTimeoutMs int             `json:"view_change_timeout_ms"`
	RequestTimeoutMs    int             `json:"request_timeout_ms"`
	WaitForAllReplies   bool            `json:"wait_for_all_replies"`
	Replicas            []ReplicaConfig `json:"replicas"`
}

// FaultTolerance returns the maximum Byzantine faults f for n replicas (f = (n-1)/3).
func FaultTolerance(n int) int {
	if n < 4 {
		return 0
	}
	return (n - 1) / 3
}

// ValidateClusterSize verifies n >= 4. FaultTolerance uses the largest f
// satisfying n >= 3f + 1, and quorum sizes account for any extra replicas.
func ValidateClusterSize(n int) error {
	if n < 4 {
		return fmt.Errorf("PBFT requires at least 4 nodes, got %d", n)
	}
	return nil
}

// DefaultClusterConfig generates a deterministic localhost or Docker cluster config for n replicas.
func DefaultClusterConfig(n int, hostPrefix string, baseP2PPort, baseClientPort, baseHTTPPort int) (*ClusterConfig, error) {
	if err := ValidateClusterSize(n); err != nil {
		return nil, err
	}
	if baseP2PPort == 0 {
		baseP2PPort = 11000
	}
	if baseClientPort == 0 {
		baseClientPort = 12000
	}
	if baseHTTPPort == 0 {
		baseHTTPPort = 13000
	}

	replicas := make([]ReplicaConfig, n)
	for i := 0; i < n; i++ {
		host := "127.0.0.1"
		if hostPrefix != "" {
			host = fmt.Sprintf("%s%d", hostPrefix, i)
		}
		replicas[i] = ReplicaConfig{
			ID:         i,
			Name:       fmt.Sprintf("pbft-node%d", i),
			Host:       host,
			P2PPort:    baseP2PPort + i,
			ClientPort: baseClientPort + i,
			HTTPPort:   baseHTTPPort + i,
		}
	}

	return &ClusterConfig{
		ClusterName:         fmt.Sprintf("pbft-n%d", n),
		N:                   n,
		F:                   FaultTolerance(n),
		CheckpointInterval:  100,
		WatermarkWindow:     400,
		ViewChangeTimeoutMs: 300000,
		RequestTimeoutMs:    600000,
		Replicas:            replicas,
	}, nil
}

// LoadClusterConfig reads and validates a JSON ClusterConfig file.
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

// SaveClusterConfig writes a ClusterConfig to disk as formatted JSON.
func SaveClusterConfig(path string, cfg *ClusterConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal cluster config: %w", err)
	}
	return os.WriteFile(path, data, 0644)
}

// Validate checks internal consistency of the cluster configuration.
func (c *ClusterConfig) Validate() error {
	if err := ValidateClusterSize(c.N); err != nil {
		return err
	}
	expectedF := FaultTolerance(c.N)
	if c.F == 0 {
		c.F = expectedF
	} else if c.F != expectedF {
		return fmt.Errorf("inconsistent f=%d for n=%d (expected %d)", c.F, c.N, expectedF)
	}
	if len(c.Replicas) != c.N {
		return fmt.Errorf("replica count %d does not match n=%d", len(c.Replicas), c.N)
	}
	if c.CheckpointInterval == 0 {
		c.CheckpointInterval = 100
	}
	if c.WatermarkWindow == 0 {
		c.WatermarkWindow = 400
	}
	if c.ViewChangeTimeoutMs == 0 {
		c.ViewChangeTimeoutMs = 300000
	}
	if c.RequestTimeoutMs == 0 {
		c.RequestTimeoutMs = 600000
	}
	seen := make(map[int]bool, c.N)
	for _, r := range c.Replicas {
		if r.ID < 0 || r.ID >= c.N {
			return fmt.Errorf("replica id %d out of range [0, %d)", r.ID, c.N)
		}
		if seen[r.ID] {
			return fmt.Errorf("duplicate replica id %d", r.ID)
		}
		seen[r.ID] = true
	}
	return nil
}

// PrimaryForView returns the primary replica ID for view v.
func (c *ClusterConfig) PrimaryForView(view uint64) int {
	return int(view % uint64(c.N))
}

// QuorumSize returns the smallest quorum whose intersection contains more than f replicas.
// For the cluster sizes used here, q = floor((n+f)/2) + 1.
func (c *ClusterConfig) QuorumSize() int {
	return (c.N+c.F)/2 + 1
}

// PrepareQuorum returns the matching Prepare messages needed in addition to Pre-Prepare.
func (c *ClusterConfig) PrepareQuorum() int {
	return c.QuorumSize() - 1
}

// CommitQuorum returns matching Commit messages needed to commit.
func (c *ClusterConfig) CommitQuorum() int {
	return c.QuorumSize()
}

// ReplyQuorum returns matching replies required to accept a result.
func (c *ClusterConfig) ReplyQuorum() int {
	return c.QuorumSize()
}

// ReplicaByID looks up a replica config by ID.
func (c *ClusterConfig) ReplicaByID(id int) (ReplicaConfig, bool) {
	for _, r := range c.Replicas {
		if r.ID == id {
			return r, true
		}
	}
	return ReplicaConfig{}, false
}
