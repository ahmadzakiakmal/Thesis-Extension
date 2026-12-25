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

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/protocol"
)

func envStr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func main() {
	nodeID := flag.Int("id", envInt("PBFT_NODE_ID", 0), "Replica ID (0..n-1)")
	clusterSize := flag.Int("n", envInt("PBFT_CLUSTER_SIZE", 4), "Cluster size n >= 3f + 1 (minimum 4)")
	configPath := flag.String("config", envStr("PBFT_CLUSTER_CONFIG", ""), "Path to cluster JSON config")
	hostPrefix := flag.String("host-prefix", envStr("PBFT_HOST_PREFIX", ""), "Host prefix when generating config (e.g., pbft-node for Docker)")
	dataDir := flag.String("data-dir", envStr("PBFT_DATA_DIR", ""), "Directory for bbolt state.db (default ./data/node{id})")
	bindAll := flag.Bool("bind-all", envBool("PBFT_BIND_ALL", false), "Bind listeners on 0.0.0.0 instead of replica host (useful in containers)")
	noSync := flag.Bool("bbolt-no-sync", envBool("PBFT_BBOLT_NOSYNC", false), "Disable fsync in bbolt (testing only)")
	httpPortOverride := flag.Int("http-port", envInt("PBFT_HTTP_PORT", 0), "Override HTTP status/metrics port")
	flag.Parse()

	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" {
		cfg, err = config.LoadClusterConfig(*configPath)
	} else {
		cfg, err = config.DefaultClusterConfig(*clusterSize, *hostPrefix, 11000, 12000, 13000)
	}
	if err != nil {
		log.Fatalf("invalid cluster config: %v", err)
	}

	selfCfg, ok := cfg.ReplicaByID(*nodeID)
	if !ok {
		log.Fatalf("replica id %d not found in cluster of size %d", *nodeID, cfg.N)
	}

	if *dataDir == "" {
		*dataDir = filepath.Join(".", "data", fmt.Sprintf("node%d", *nodeID))
	}
	dbPath := filepath.Join(*dataDir, "state.db")

	store, err := app.OpenStore(dbPath, *noSync)
	if err != nil {
		log.Fatalf("open bbolt store: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("error closing bbolt store: %v", err)
		}
	}()

	sm := app.NewStateMachine(store)

	p2pListen := selfCfg.P2PAddr()
	clientListen := selfCfg.ClientAddr()
	httpPort := selfCfg.HTTPPort
	if *httpPortOverride > 0 {
		httpPort = *httpPortOverride
	}
	httpListen := fmt.Sprintf("%s:%d", selfCfg.Host, httpPort)
	if *bindAll {
		p2pListen = fmt.Sprintf("0.0.0.0:%d", selfCfg.P2PPort)
		clientListen = fmt.Sprintf("0.0.0.0:%d", selfCfg.ClientPort)
		httpListen = fmt.Sprintf("0.0.0.0:%d", httpPort)
	}

	node, err := protocol.NewNode(*nodeID, cfg, sm, p2pListen, clientListen)
	if err != nil {
		log.Fatalf("create pbft node: %v", err)
	}
	node.Start()
	defer node.Stop()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(node.Status())
	})
	mux.HandleFunc("/status/persistence", func(w http.ResponseWriter, r *http.Request) {
		seq, err := store.LastExecSeq()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			LastPersistedSeq uint64 `json:"last_persisted_seq"`
		}{LastPersistedSeq: seq})
	})
	mux.HandleFunc("/metrics/storage", func(w http.ResponseWriter, r *http.Request) {
		stats, err := store.GetStorageStats()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stats)
	})
	mux.HandleFunc("/metrics/network", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(node.Status().Network)
	})

	httpSrv := &http.Server{
		Addr:    httpListen,
		Handler: mux,
	}
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("[node %d] HTTP metrics server error: %v", *nodeID, err)
		}
	}()

	log.Printf("=== PBFT Replica %d/%d Started (f=%d) ===", *nodeID, cfg.N, cfg.F)
	log.Printf("  P2P Listen:    %s", node.P2PAddr())
	log.Printf("  Client Listen: %s", node.ClientAddr())
	log.Printf("  HTTP Metrics:  http://%s", httpListen)
	log.Printf("  bbolt DB:      %s", dbPath)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	log.Printf("[node %d] shutting down...", *nodeID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}
