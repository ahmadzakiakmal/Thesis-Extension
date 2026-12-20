package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/protocol"
)

func envString(key, fallback string) string { if value := os.Getenv(key); value != "" { return value }; return fallback }
func envInt(key string, fallback int) int {
	if value := os.Getenv(key); value != "" { if parsed, err := strconv.Atoi(value); err == nil { return parsed } }
	return fallback
}
func envBool(key string, fallback bool) bool {
	if value := os.Getenv(key); value != "" { if parsed, err := strconv.ParseBool(value); err == nil { return parsed } }
	return fallback
}

func main() {
	nodeID := flag.Int("id", envInt("SHARPER_NODE_ID", 0), "Flattened replica ID in [0,S*n)")
	shards := flag.Int("shards", envInt("SHARPER_SHARDS", 2), "Number of committees")
	nodesPerShard := flag.Int("nodes-per-shard", envInt("SHARPER_NODES_PER_SHARD", 4), "Replicas per committee, n=3f+1")
	configPath := flag.String("config", envString("SHARPER_CLUSTER_CONFIG", ""), "Cluster JSON config")
	dataDir := flag.String("data-dir", envString("SHARPER_DATA_DIR", ""), "Directory for this replica's bbolt database")
	bindAll := flag.Bool("bind-all", envBool("SHARPER_BIND_ALL", false), "Bind listeners on 0.0.0.0")
	noSync := flag.Bool("bbolt-no-sync", envBool("SHARPER_BBOLT_NOSYNC", false), "Disable bbolt fsync for testing")
	conflictMode := flag.String("conflict-mode", envString("SHARPER_CONFLICT_MODE", ""), "Conflict handling mode: standard or super")
	baseP2P := flag.Int("p2p-base", envInt("SHARPER_P2P_BASE", 24000), "Base P2P port")
	baseClient := flag.Int("client-base", envInt("SHARPER_CLIENT_BASE", 25000), "Base client port")
	baseHTTP := flag.Int("http-base", envInt("SHARPER_HTTP_BASE", 26000), "Base HTTP metrics port")
	httpOverride := flag.Int("http-port", envInt("SHARPER_HTTP_PORT", 0), "Override this replica's HTTP port")
	flag.Parse()

	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" {
		cfg, err = config.LoadClusterConfig(*configPath)
	} else {
		cfg = config.DefaultClusterConfig(*shards, *nodesPerShard, *baseP2P, *baseClient, *baseHTTP)
		err = cfg.Validate()
	}
	if err != nil { log.Fatalf("invalid SharPer configuration: %v", err) }
	if *conflictMode != "" { cfg.ConflictMode = *conflictMode; if err := cfg.Validate(); err != nil { log.Fatal(err) } }
	self, ok := cfg.GetReplica(*nodeID)
	if !ok { log.Fatalf("replica id %d is not configured", *nodeID) }
	if *dataDir == "" { *dataDir = filepath.Join("data", fmt.Sprintf("shard%d", self.ShardID), fmt.Sprintf("node%d", self.LocalID)) }
	store, err := app.OpenStore(filepath.Join(*dataDir, "state.db"), *noSync)
	if err != nil { log.Fatalf("open bbolt store: %v", err) }
	defer func() { if err := store.Close(); err != nil { log.Printf("close bbolt store: %v", err) } }()

	p2pListen, clientListen, httpListen := self.P2PAddr(), self.ClientAddr(), self.HTTPAddr()
	if *bindAll { p2pListen = fmt.Sprintf("0.0.0.0:%d", self.P2PPort); clientListen = fmt.Sprintf("0.0.0.0:%d", self.ClientPort) }
	httpPort := self.HTTPPort
	if *httpOverride > 0 { httpPort = *httpOverride }
	if *bindAll { httpListen = fmt.Sprintf("0.0.0.0:%d", httpPort) } else { httpListen = fmt.Sprintf("%s:%d", self.Host, httpPort) }
	node, err := protocol.NewNode(*nodeID, cfg, app.NewStateMachine(store), p2pListen, clientListen)
	if err != nil { log.Fatalf("create SharPer node: %v", err) }
	node.Start()
	defer node.Stop()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", "application/json"); _, _ = w.Write([]byte(`{"status":"ok"}`)) })
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(node.Status()) })
	mux.HandleFunc("/metrics/storage", func(w http.ResponseWriter, _ *http.Request) {
		stats, err := store.GetStorageStats(); if err != nil { http.Error(w, err.Error(), http.StatusInternalServerError); return }
		w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(stats)
	})
	mux.HandleFunc("/metrics/network", func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(node.Status().Network) })
	server := &http.Server{Addr: httpListen, Handler: mux, ReadHeaderTimeout: 5*time.Second}
	go func() { if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed { log.Printf("[node %d] HTTP server: %v", *nodeID, err) } }()
	log.Printf("SharPer replica %d (shard=%d local=%d, S=%d n_i=%d f_i=%d) started", *nodeID, self.ShardID, self.LocalID, cfg.NumShards, cfg.NodesPerShard, cfg.FPerShard)
	log.Printf("P2P=%s client=%s HTTP=http://%s", node.P2PAddr(), node.ClientAddr(), httpListen)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

