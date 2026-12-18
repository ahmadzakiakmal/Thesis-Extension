package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/client"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/config"
)

type BenchmarkRecord struct {
	Baseline        string  `json:"baseline"`
	NumShards       int     `json:"num_shards"`
	NodesPerShard   int     `json:"nodes_per_shard"`
	FPerShard       int     `json:"f_per_shard"`
	CrossShardRatio float64 `json:"cross_shard_ratio"`
	TxType          string  `json:"tx_type"`
	Concurrency     int     `json:"concurrency"`
	ReqID           string  `json:"req_id"`
	LatencyMs       float64 `json:"latency_ms"`
	Success         bool    `json:"success"`
	Timestamp       string  `json:"timestamp"`
}

type BenchmarkSummary struct {
	Baseline        string  `json:"baseline"`
	Mode            string  `json:"mode"`
	NumShards       int     `json:"num_shards"`
	NodesPerShard   int     `json:"nodes_per_shard"`
	FPerShard       int     `json:"f_per_shard"`
	CrossShardRatio float64 `json:"cross_shard_ratio"`
	Concurrency     int     `json:"concurrency"`
	TotalRequests   int     `json:"total_requests"`
	Successful      int     `json:"successful_requests"`
	Failed          int     `json:"failed_requests"`
	SuccessRatePct  float64 `json:"success_rate_pct"`
	ElapsedSeconds  float64 `json:"elapsed_seconds"`
	ThroughputTPS   float64 `json:"throughput_tps"`
	AvgLatencyMs    float64 `json:"avg_latency_ms"`
	MinLatencyMs    float64 `json:"min_latency_ms"`
	P50LatencyMs    float64 `json:"p50_latency_ms"`
	P95LatencyMs    float64 `json:"p95_latency_ms"`
	P99LatencyMs    float64 `json:"p99_latency_ms"`
	MaxLatencyMs    float64 `json:"max_latency_ms"`
}

func main() {
	mode := flag.String("mode", "latency", "latency, concurrency, sweep, or ratio-sweep")
	shards := flag.Int("shards", 2, "Number of committees")
	nodes := flag.Int("nodes-per-shard", 4, "Replicas per committee")
	configPath := flag.String("config", "", "Cluster configuration JSON")
	iterations := flag.Int("n", 100, "Number of workflow iterations")
	concurrency := flag.Int("concurrency", 1, "Concurrent workflows")
	sweep := flag.String("sweep", "1,10,25,50,100", "Concurrency levels for sweep mode")
	ratio := flag.Float64("cross-shard-ratio", 0, "Fraction of workflows targeting two shards")
	ratios := flag.String("ratios", "0.0,0.05,0.15,0.30", "Ratios for ratio-sweep mode")
	packageID := flag.String("pkg", "PKG-001", "Catalog package ID")
	signature := flag.String("sig", "sig_acme_electronics_001", "Supplier signature")
	timeoutMs := flag.Int("timeout-ms", 10000, "Timeout for each consensus request")
	outDir := flag.String("out-dir", "./results", "Directory for CSV and JSON output")
	muxPool := flag.Int("mux-pool", 4, "Persistent client connections shared by workers")
	flag.Parse()
	if *iterations < 1 || *concurrency < 1 || *ratio < 0 || *ratio > 1 { log.Fatal("n and concurrency must be positive, and cross-shard-ratio must be between 0 and 1") }
	var cfg *config.ClusterConfig
	var err error
	if *configPath != "" { cfg, err = config.LoadClusterConfig(*configPath) } else { cfg = config.DefaultClusterConfig(*shards, *nodes, 0, 0, 0); err = cfg.Validate() }
	if err != nil { log.Fatalf("cluster configuration: %v", err) }
	if cfg.NumShards < 2 && *ratio > 0 { log.Fatal("cross-shard workloads require at least two shards") }
	if *muxPool < 1 { *muxPool = 1 }
	pool := make([]*client.Client, 0, *muxPool)
	for i := 0; i < *muxPool; i++ {
		c, err := client.NewClient(cfg, fmt.Sprintf("benchmark-%d-%d", time.Now().UnixNano(), i))
		if err != nil { log.Fatalf("create client mux %d: %v", i, err) }
		pool = append(pool, c)
	}
	defer func() { for _, c := range pool { c.Close() } }()
	if err := os.MkdirAll(*outDir, 0755); err != nil { log.Fatalf("create output directory: %v", err) }

	levels := []int{*concurrency}
	if strings.EqualFold(*mode, "latency") { levels = []int{1} }
	if strings.EqualFold(*mode, "sweep") {
		levels, err = parseInts(*sweep)
		if err != nil { log.Fatal(err) }
	}
	ratioList := []float64{*ratio}
	if strings.EqualFold(*mode, "ratio-sweep") {
		ratioList, err = parseFloats(*ratios)
		if err != nil { log.Fatal(err) }
		for _, value := range ratioList { if value < 0 || value > 1 { log.Fatalf("ratio %g is outside [0,1]", value) } }
		if cfg.NumShards < 2 { for _, value := range ratioList { if value > 0 { log.Fatal("ratio-sweep with positive ratios requires at least two shards") } } }
	}
	if !strings.EqualFold(*mode, "latency") && !strings.EqualFold(*mode, "concurrency") && !strings.EqualFold(*mode, "sweep") && !strings.EqualFold(*mode, "ratio-sweep") { log.Fatalf("unknown mode %q", *mode) }
	for _, crossRatio := range ratioList {
		for _, level := range levels {
			runBenchmark(cfg, pool, *mode, *iterations, level, crossRatio, *packageID, *signature, *timeoutMs, *outDir)
		}
	}
}

func runBenchmark(cfg *config.ClusterConfig, clients []*client.Client, mode string, iterations, concurrency int, ratio float64, packageID, signature string, timeoutMs int, outDir string) {
	runID := time.Now().Format("20060102_150405")
	jobs := make(chan int, iterations)
	for i := 1; i <= iterations; i++ { jobs <- i }
	close(jobs)
	records := make([]BenchmarkRecord, 0, iterations*6)
	var mu sync.Mutex
	var workers sync.WaitGroup
	started := time.Now()
	for worker := 0; worker < concurrency; worker++ {
		workers.Add(1)
		go func(workerID int) {
			defer workers.Done()
			cli := clients[workerID%len(clients)]
			for iter := range jobs {
				initiator := (iter - 1) % cfg.NumShards
				txType := "intra_shard"
				targets := []int{initiator}
				if float64((iter-1)%10000)/10000 < ratio {
					txType = "cross_shard"
					partner := (initiator + 1) % cfg.NumShards
					targets = []int{initiator, partner}
				}
				prefix := fmt.Sprintf("r%s-c%d-w%d-i%05d", runID, concurrency, workerID, iter)
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*6*time.Millisecond)
				steps, err := cli.ExecuteWorkflow(ctx, fmt.Sprintf("bench-c%d", workerID), prefix, packageID, signature, targets)
				cancel()
				timestamp := time.Now().UTC().Format(time.RFC3339Nano)
				mu.Lock()
				for _, step := range steps {
					records = append(records, BenchmarkRecord{Baseline: "sharper", NumShards: cfg.NumShards,
						NodesPerShard: cfg.NodesPerShard, FPerShard: cfg.FPerShard, CrossShardRatio: ratio,
						TxType: txType, Concurrency: concurrency, ReqID: step.ReqID,
						LatencyMs: round3(float64(step.Latency.Microseconds())/1000), Success: step.Success, Timestamp: timestamp})
				}
				if err != nil && len(steps) == 0 {
					records = append(records, BenchmarkRecord{Baseline: "sharper", NumShards: cfg.NumShards,
						NodesPerShard: cfg.NodesPerShard, FPerShard: cfg.FPerShard, CrossShardRatio: ratio,
						TxType: txType, Concurrency: concurrency, ReqID: prefix, Success: false, Timestamp: timestamp})
				}
				mu.Unlock()
			}
		}(worker)
	}
	workers.Wait()
	elapsed := time.Since(started)
	summary := summarize(cfg, mode, concurrency, ratio, records, elapsed)
	base := fmt.Sprintf("sharper_s%d_n%d_f%d_r%s_c%d_%s", cfg.NumShards, cfg.NodesPerShard, cfg.FPerShard, strings.ReplaceAll(strconv.FormatFloat(ratio, 'f', 3, 64), ".", "p"), concurrency, runID)
	if err := writeCSV(filepath.Join(outDir, base+".csv"), records); err != nil { log.Fatalf("write benchmark CSV: %v", err) }
	if err := writeJSON(filepath.Join(outDir, base+".json"), records); err != nil { log.Fatalf("write benchmark JSON: %v", err) }
	if err := writeJSON(filepath.Join(outDir, base+"_summary.json"), summary); err != nil { log.Fatalf("write summary JSON: %v", err) }
	fmt.Printf("SharPer S=%d n_i=%d f_i=%d ratio=%.3f concurrency=%d, success %.1f%%, throughput %.2f req/s\n",
		cfg.NumShards, cfg.NodesPerShard, cfg.FPerShard, ratio, concurrency, summary.SuccessRatePct, summary.ThroughputTPS)
}

func summarize(cfg *config.ClusterConfig, mode string, concurrency int, ratio float64, records []BenchmarkRecord, elapsed time.Duration) BenchmarkSummary {
	latencies := make([]float64, 0, len(records))
	var sum float64
	success := 0
	for _, r := range records { if r.Success { success++; latencies = append(latencies, r.LatencyMs); sum += r.LatencyMs } }
	sort.Float64s(latencies)
	s := BenchmarkSummary{Baseline: "sharper", Mode: mode, NumShards: cfg.NumShards, NodesPerShard: cfg.NodesPerShard,
		FPerShard: cfg.FPerShard, CrossShardRatio: ratio, Concurrency: concurrency, TotalRequests: len(records),
		Successful: success, Failed: len(records)-success, ElapsedSeconds: round3(elapsed.Seconds())}
	if len(records) > 0 { s.SuccessRatePct = round3(100*float64(success)/float64(len(records))) }
	if elapsed > 0 { s.ThroughputTPS = round3(float64(success)/elapsed.Seconds()) }
	if len(latencies) > 0 {
		s.AvgLatencyMs = round3(sum/float64(len(latencies))); s.MinLatencyMs = latencies[0]
		s.P50LatencyMs, s.P95LatencyMs, s.P99LatencyMs = percentile(latencies, .50), percentile(latencies, .95), percentile(latencies, .99)
		s.MaxLatencyMs = latencies[len(latencies)-1]
	}
	return s
}

func parseInts(raw string) ([]int, error) {
	var values []int
	for _, token := range strings.Split(raw, ",") { value, err := strconv.Atoi(strings.TrimSpace(token)); if err != nil || value < 1 { return nil, fmt.Errorf("invalid positive integer %q", token) }; values = append(values, value) }
	return values, nil
}
func parseFloats(raw string) ([]float64, error) {
	var values []float64
	for _, token := range strings.Split(raw, ",") { value, err := strconv.ParseFloat(strings.TrimSpace(token), 64); if err != nil { return nil, fmt.Errorf("invalid ratio %q", token) }; values = append(values, value) }
	return values, nil
}
func percentile(values []float64, p float64) float64 { if len(values) == 0 { return 0 }; idx := int(math.Ceil(float64(len(values))*p))-1; if idx < 0 { idx = 0 }; if idx >= len(values) { idx = len(values)-1 }; return values[idx] }
func round3(v float64) float64 { return math.Round(v*1000)/1000 }
func writeCSV(path string, records []BenchmarkRecord) error {
	f, err := os.Create(path); if err != nil { return err }; defer f.Close()
	w := csv.NewWriter(f)
	if err := w.Write([]string{"baseline", "num_shards", "nodes_per_shard", "f_per_shard", "cross_shard_ratio", "tx_type", "concurrency", "req_id", "latency_ms", "success", "timestamp"}); err != nil { return err }
	for _, r := range records {
		if err := w.Write([]string{r.Baseline, strconv.Itoa(r.NumShards), strconv.Itoa(r.NodesPerShard), strconv.Itoa(r.FPerShard),
			strconv.FormatFloat(r.CrossShardRatio, 'f', 3, 64), r.TxType, strconv.Itoa(r.Concurrency), r.ReqID,
			strconv.FormatFloat(r.LatencyMs, 'f', 3, 64), strconv.FormatBool(r.Success), r.Timestamp}); err != nil { return err }
	}
	w.Flush(); return w.Error()
}
func writeJSON(path string, value interface{}) error { raw, err := json.MarshalIndent(value, "", "  "); if err != nil { return err }; return os.WriteFile(path, raw, 0644) }

