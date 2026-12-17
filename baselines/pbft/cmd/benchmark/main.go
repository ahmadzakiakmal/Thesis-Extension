package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/config"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/protocol"
)

// BenchmarkRecord matches the exact CSV/JSON schema required for journal benchmarking.
type BenchmarkRecord struct {
	Baseline    string  `json:"baseline"`
	NNodes      int     `json:"n_nodes"`
	FFaults     int     `json:"f_faults"`
	Concurrency int     `json:"concurrency"`
	ReqID       string  `json:"req_id"`
	LatencyMs   float64 `json:"latency_ms"`
	Success     bool    `json:"success"`
	Timestamp   string  `json:"timestamp"`
}

// BenchmarkSummary captures aggregate metrics alongside optional replica storage/network snapshots.
type BenchmarkSummary struct {
	Baseline         string                 `json:"baseline"`
	Mode             string                 `json:"mode"`
	NNodes           int                    `json:"n_nodes"`
	FFaults          int                    `json:"f_faults"`
	Concurrency      int                    `json:"concurrency"`
	TotalRequests    int                    `json:"total_requests"`
	SuccessfulReqs   int                    `json:"successful_requests"`
	FailedReqs       int                    `json:"failed_requests"`
	SuccessRatePct   float64                `json:"success_rate_pct"`
	ElapsedSeconds   float64                `json:"elapsed_seconds"`
	ThroughputTPS    float64                `json:"throughput_tps"`
	AvgLatencyMs     float64                `json:"avg_latency_ms"`
	MinLatencyMs     float64                `json:"min_latency_ms"`
	P50LatencyMs     float64                `json:"p50_latency_ms"`
	P95LatencyMs     float64                `json:"p95_latency_ms"`
	P99LatencyMs     float64                `json:"p99_latency_ms"`
	MaxLatencyMs     float64                `json:"max_latency_ms"`
	Replica0Status   *protocol.NodeStatus   `json:"replica0_status,omitempty"`
}

func main() {
	mode := flag.String("mode", "latency", "Benchmark mode: latency, concurrency, sweep")
	iterations := flag.Int("n", 100, "Number of workflow iterations (per configuration / total across workers)")
	nodes := flag.Int("nodes", 4, "Cluster size n = 3f + 1 (4, 7, 10, 13, 16, 19)")
	configPath := flag.String("config", "", "Path to cluster JSON config (optional; defaults to localhost DefaultClusterConfig)")
	concurrency := flag.Int("concurrency", 1, "Number of concurrent clients")
	sweepList := flag.String("sweep", "1,10,25,50,100", "Comma-separated concurrency levels for -mode=sweep")
	packageID := flag.String("pkg", "PKG-001", "Package ID to use")
	signature := flag.String("sig", "sig_acme_electronics_001", "Package signature to validate")
	timeoutMs := flag.Int("timeout-ms", 15000, "Per-request PBFT quorum timeout in ms")
	outDir := flag.String("out-dir", "./results", "Directory for CSV and JSON results")
	muxPoolSize := flag.Int("mux-pool", 4, "Number of persistent TCP client muxes shared across workers")
	flag.Parse()

	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" {
		cfg, err = config.LoadClusterConfig(*configPath)
	} else {
		cfg, err = config.DefaultClusterConfig(*nodes, "", 11000, 12000, 13000)
	}
	if err != nil {
		log.Fatalf("invalid cluster config: %v", err)
	}

	if err := os.MkdirAll(*outDir, 0755); err != nil {
		log.Fatalf("create output directory: %v", err)
	}

	var levels []int
	switch strings.ToLower(*mode) {
	case "latency":
		levels = []int{1}
	case "concurrency":
		if *concurrency < 1 {
			*concurrency = 1
		}
		levels = []int{*concurrency}
	case "sweep":
		for _, tok := range strings.Split(*sweepList, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			v, err := strconv.Atoi(tok)
			if err != nil || v < 1 {
				log.Fatalf("invalid concurrency level %q in -sweep", tok)
			}
			levels = append(levels, v)
		}
	default:
		log.Fatalf("unknown -mode=%q (expected latency, concurrency, or sweep)", *mode)
	}

	poolSize := *muxPoolSize
	if poolSize < 1 {
		poolSize = 1
	}

	clients := make([]*client.Client, 0, poolSize)
	for i := 0; i < poolSize; i++ {
		c, err := client.NewClient(cfg, fmt.Sprintf("bench-mux-%d-%d", time.Now().UnixNano(), i))
		if err != nil {
			log.Fatalf("create pbft client %d: %v", i, err)
		}
		clients = append(clients, c)
	}
	defer func() {
		for _, c := range clients {
			c.Close()
		}
	}()

	if connected := clients[0].ConnectedReplicas(); connected < cfg.ReplyQuorum() {
		log.Fatalf("only %d/%d replicas reachable (need at least 2f+1=%d)", connected, cfg.N, cfg.ReplyQuorum())
	}

	for _, conc := range levels {
		runBenchmark(cfg, clients, *mode, *iterations, conc, *packageID, *signature, *timeoutMs, *outDir)
	}
}

func runBenchmark(
	cfg *config.ClusterConfig,
	clients []*client.Client,
	mode string,
	iterations int,
	concurrency int,
	packageID string,
	signature string,
	timeoutMs int,
	outDir string,
) {
	fmt.Println("========================================")
	fmt.Println("   CLASSICAL PBFT BENCHMARK")
	fmt.Println("========================================")
	fmt.Printf("Baseline:    pbft (single-layer)\n")
	fmt.Printf("Cluster:     n=%d, f=%d (quorum=%d)\n", cfg.N, cfg.F, cfg.ReplyQuorum())
	fmt.Printf("Mode:        %s\n", mode)
	fmt.Printf("Iterations:  %d workflows (%d PBFT consensus requests)\n", iterations, iterations*6)
	fmt.Printf("Concurrency: %d clients\n", concurrency)
	fmt.Println("========================================")

	runID := time.Now().Format("20060102_150405")
	jobs := make(chan int, iterations)
	for i := 1; i <= iterations; i++ {
		jobs <- i
	}
	close(jobs)

	var mu sync.Mutex
	records := make([]BenchmarkRecord, 0, iterations*6)
	var wg sync.WaitGroup

	startWall := time.Now()
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			cli := clients[workerID%len(clients)]
			clientID := fmt.Sprintf("bench-c%d", workerID)

			for iter := range jobs {
				iterPrefix := fmt.Sprintf("r%s-c%d-i%04d", runID, concurrency, iter)
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*6*time.Millisecond)
				steps, err := cli.ExecuteWorkflow(ctx, clientID, iterPrefix, packageID, signature)
				cancel()

				ts := time.Now().UTC().Format(time.RFC3339Nano)
				mu.Lock()
				for _, st := range steps {
					records = append(records, BenchmarkRecord{
						Baseline:    "pbft",
						NNodes:      cfg.N,
						FFaults:     cfg.F,
						Concurrency: concurrency,
						ReqID:       st.ReqID,
						LatencyMs:   round3(float64(st.Latency.Microseconds()) / 1000.0),
						Success:     st.Success,
						Timestamp:   ts,
					})
				}
				if err != nil && len(steps) == 0 {
					records = append(records, BenchmarkRecord{
						Baseline:    "pbft",
						NNodes:      cfg.N,
						FFaults:     cfg.F,
						Concurrency: concurrency,
						ReqID:       iterPrefix,
						LatencyMs:   0,
						Success:     false,
						Timestamp:   ts,
					})
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(startWall)

	summary := computeSummary(cfg, mode, concurrency, records, elapsed)
	if status := fetchNodeStatus(cfg.Replicas[0].HTTPAddr()); status != nil {
		summary.Replica0Status = status
	}

	baseName := fmt.Sprintf("pbft_n%d_f%d_c%d_%s", cfg.N, cfg.F, concurrency, runID)
	csvPath := filepath.Join(outDir, baseName+".csv")
	jsonPath := filepath.Join(outDir, baseName+".json")
	summaryPath := filepath.Join(outDir, baseName+"_summary.json")

	if err := writeCSV(csvPath, records); err != nil {
		log.Fatalf("write CSV %s: %v", csvPath, err)
	}
	if err := writeJSON(jsonPath, records); err != nil {
		log.Fatalf("write JSON %s: %v", jsonPath, err)
	}
	if err := writeJSON(summaryPath, summary); err != nil {
		log.Fatalf("write summary JSON %s: %v", summaryPath, err)
	}

	fmt.Printf("Completed %d requests in %.2fs | Success: %d/%d (%.1f%%) | TPS: %.2f\n",
		summary.TotalRequests, summary.ElapsedSeconds,
		summary.SuccessfulReqs, summary.TotalRequests, summary.SuccessRatePct, summary.ThroughputTPS)
	fmt.Printf("Latency (ms): avg=%.3f p50=%.3f p95=%.3f p99=%.3f max=%.3f\n",
		summary.AvgLatencyMs, summary.P50LatencyMs, summary.P95LatencyMs, summary.P99LatencyMs, summary.MaxLatencyMs)
	fmt.Printf("Saved CSV:     %s\n", csvPath)
	fmt.Printf("Saved JSON:    %s\n", jsonPath)
	fmt.Printf("Saved Summary: %s\n\n", summaryPath)
}

func computeSummary(cfg *config.ClusterConfig, mode string, concurrency int, records []BenchmarkRecord, elapsed time.Duration) BenchmarkSummary {
	latencies := make([]float64, 0, len(records))
	var sum float64
	successCount := 0
	for _, r := range records {
		if r.Success {
			successCount++
			latencies = append(latencies, r.LatencyMs)
			sum += r.LatencyMs
		}
	}
	sort.Float64s(latencies)

	s := BenchmarkSummary{
		Baseline:       "pbft",
		Mode:           mode,
		NNodes:         cfg.N,
		FFaults:        cfg.F,
		Concurrency:    concurrency,
		TotalRequests:  len(records),
		SuccessfulReqs: successCount,
		FailedReqs:     len(records) - successCount,
		ElapsedSeconds: round3(elapsed.Seconds()),
	}
	if len(records) > 0 {
		s.SuccessRatePct = round3(float64(successCount) / float64(len(records)) * 100.0)
	}
	if elapsed.Seconds() > 0 {
		s.ThroughputTPS = round3(float64(successCount) / elapsed.Seconds())
	}
	if len(latencies) > 0 {
		s.AvgLatencyMs = round3(sum / float64(len(latencies)))
		s.MinLatencyMs = latencies[0]
		s.P50LatencyMs = percentile(latencies, 0.50)
		s.P95LatencyMs = percentile(latencies, 0.95)
		s.P99LatencyMs = percentile(latencies, 0.99)
		s.MaxLatencyMs = latencies[len(latencies)-1]
	}
	return s
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func fetchNodeStatus(httpAddr string) *protocol.NodeStatus {
	cli := &http.Client{Timeout: 2 * time.Second}
	resp, err := cli.Get(fmt.Sprintf("http://%s/status", httpAddr))
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var st protocol.NodeStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil
	}
	return &st
}

func writeCSV(path string, records []BenchmarkRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := csv.NewWriter(f)
	defer w.Flush()

	if err := w.Write([]string{
		"baseline", "n_nodes", "f_faults", "concurrency", "req_id", "latency_ms", "success", "timestamp",
	}); err != nil {
		return err
	}

	for _, r := range records {
		if err := w.Write([]string{
			r.Baseline,
			strconv.Itoa(r.NNodes),
			strconv.Itoa(r.FFaults),
			strconv.Itoa(r.Concurrency),
			r.ReqID,
			strconv.FormatFloat(r.LatencyMs, 'f', 3, 64),
			strconv.FormatBool(r.Success),
			r.Timestamp,
		}); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(path string, v interface{}) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0644)
}
