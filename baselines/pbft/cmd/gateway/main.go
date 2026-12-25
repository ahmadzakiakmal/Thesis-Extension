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
	"syscall"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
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

func main() {
	clusterSize := flag.Int("n", envInt("PBFT_CLUSTER_SIZE", 4), "Cluster size n >= 3f + 1 (minimum 4)")
	configPath := flag.String("config", envStr("PBFT_CLUSTER_CONFIG", ""), "Path to cluster JSON config")
	httpPort := flag.Int("port", envInt("PBFT_GATEWAY_PORT", 8080), "HTTP gateway listen port")
	timeoutMs := flag.Int("timeout-ms", envInt("PBFT_REQUEST_TIMEOUT_MS", 600000), "PBFT consensus timeout per request in ms")
	flag.Parse()

	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" {
		cfg, err = config.LoadClusterConfig(*configPath)
	} else {
		cfg, err = config.DefaultClusterConfig(*clusterSize, "", 11000, 12000, 13000)
	}
	if err != nil {
		log.Fatalf("load cluster config: %v", err)
	}

	pbftClient, err := client.NewClient(cfg, "pbft-http-gateway")
	if err != nil {
		log.Fatalf("init pbft client: %v", err)
	}
	defer pbftClient.Close()

	persistenceURLs, err := pbftClient.ReplicaPersistenceURLs()
	if err != nil {
		log.Fatalf("configure replica persistence checks: %v", err)
	}
	persistence := newPersistenceMonitor(persistenceURLs)
	defer persistence.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"status":"ok","connected_replicas":%d,"n":%d,"f":%d,"request_timeout_ms":%d}`,
			pbftClient.ConnectedReplicas(), cfg.N, cfg.F, *timeoutMs)
	})

	// Route all application requests (/info, /session/...) strictly through full PBFT consensus.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, `{"error":"failed to read body"}`, http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()

		clientID := r.Header.Get("X-Client-ID")
		if clientID == "" {
			clientID = "http-gateway"
		}
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			reqID = pbftClient.NextReqID(clientID)
		}

		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(*timeoutMs)*time.Millisecond)
		defer cancel()

		requestStarted := time.Now()
		resp, seq, _, err := pbftClient.ExecuteQuorum(ctx, clientID, reqID, app.AppRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Body:   string(bodyBytes),
		})
		if err == nil {
			err = persistence.Wait(ctx, seq)
		}
		latency := time.Since(requestStarted)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = fmt.Fprintf(w, `{"error":%q,"latency_ms":%.3f}`, err.Error(), float64(latency.Microseconds())/1000.0)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-PBFT-Latency-Ms", fmt.Sprintf("%.3f", float64(latency.Microseconds())/1000.0))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(resp.Body))
	})

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", *httpPort),
		Handler: mux,
	}

	go func() {
		log.Printf("PBFT HTTP Gateway listening on :%d (n=%d, f=%d, connected=%d, request_timeout_ms=%d)",
			*httpPort, cfg.N, cfg.F, pbftClient.ConnectedReplicas(), *timeoutMs)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("gateway server error: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
