package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
)

func main() {
	shards := flag.Int("shards", envInt("SHARPER_SHARDS", 2), "Number of committees")
	nodesPerShard := flag.Int("nodes-per-shard", envInt("SHARPER_NODES_PER_SHARD", 4), "Replicas per committee")
	configPath := flag.String("config", envString("SHARPER_CLUSTER_CONFIG", ""), "Cluster JSON config")
	port := flag.Int("port", envInt("SHARPER_GATEWAY_PORT", 8081), "HTTP gateway port")
	timeoutMs := flag.Int("timeout-ms", envInt("SHARPER_REQUEST_TIMEOUT_MS", 10000), "Consensus timeout per operation")
	flag.Parse()
	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" { cfg, err = config.LoadClusterConfig(*configPath) } else { cfg = config.DefaultClusterConfig(*shards, *nodesPerShard, 14000, 15000, 16000); err = cfg.Validate() }
	if err != nil { log.Fatalf("load SharPer config: %v", err) }
	sharperClient, err := client.NewClient(cfg, "sharper-http-gateway")
	if err != nil { log.Fatalf("create SharPer client: %v", err) }
	defer sharperClient.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","connected_replicas":%d,"num_shards":%d,"nodes_per_shard":%d,"f_per_shard":%d}`,
			sharperClient.ConnectedReplicas(), cfg.NumShards, cfg.NodesPerShard, cfg.FPerShard)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil { http.Error(w, `{"error":"failed to read body"}`, http.StatusBadRequest); return }
		_ = r.Body.Close()
		shard := 0
		if value := strings.TrimSpace(r.Header.Get("X-Shard-ID")); value != "" {
			shard, err = strconv.Atoi(value)
			if err != nil || shard < 0 || shard >= cfg.NumShards { http.Error(w, `{"error":"invalid X-Shard-ID"}`, http.StatusBadRequest); return }
		}
		targets, err := parseTargets(r.Header.Get("X-Target-Shards"), shard, r.Header.Get("X-Cross-Shard"), cfg.NumShards)
		if err != nil { http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest); return }
		clientID := r.Header.Get("X-Client-ID")
		if clientID == "" { clientID = "sharper-http-gateway" }
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" { reqID = sharperClient.NextReqID(clientID) }
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(*timeoutMs)*time.Millisecond)
		defer cancel()
		response, latency, err := sharperClient.Execute(ctx, clientID, reqID, targets, app.AppRequest{Method: r.Method, Path: r.URL.Path, Body: string(body)})
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.Header().Set("X-SharPer-Latency-Ms", fmt.Sprintf("%.3f", float64(latency.Microseconds())/1000))
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = fmt.Fprintf(w, `{"error":%q,"latency_ms":%.3f}`, err.Error(), float64(latency.Microseconds())/1000)
			return
		}
		w.Header().Set("X-SharPer-Latency-Ms", fmt.Sprintf("%.3f", float64(latency.Microseconds())/1000))
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write([]byte(response.Body))
	})
	server := &http.Server{Addr: fmt.Sprintf(":%d", *port), Handler: mux, ReadHeaderTimeout: 5*time.Second}
	go func() { log.Printf("SharPer gateway listening on :%d (S=%d n_i=%d f_i=%d)", *port, cfg.NumShards, cfg.NodesPerShard, cfg.FPerShard); if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed { log.Printf("gateway: %v", err) } }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

func parseTargets(raw string, shard int, crossFlag string, shardCount int) ([]int, error) {
	if strings.TrimSpace(raw) != "" {
		parts := strings.Split(raw, ",")
		targets := make([]int, 0, len(parts))
		seen := make(map[int]bool)
		for _, part := range parts {
			value, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || value < 0 || value >= shardCount { return nil, fmt.Errorf("invalid X-Target-Shards value %q", part) }
			if seen[value] { return nil, fmt.Errorf("duplicate target shard %d", value) }
			seen[value] = true
			targets = append(targets, value)
		}
		return targets, nil
	}
	if strings.EqualFold(strings.TrimSpace(crossFlag), "true") {
		partner := (shard + 1) % shardCount
		if partner == shard { return nil, fmt.Errorf("cross-shard requests require at least two shards") }
		return []int{shard, partner}, nil
	}
	return []int{shard}, nil
}

func envString(key, fallback string) string { if value := os.Getenv(key); value != "" { return value }; return fallback }
func envInt(key string, fallback int) int { if value := os.Getenv(key); value != "" { if parsed, err := strconv.Atoi(value); err == nil { return parsed } }; return fallback }

