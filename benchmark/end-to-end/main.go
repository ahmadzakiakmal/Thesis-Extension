package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type gatewayHealth struct {
	Status            string `json:"status"`
	ConnectedReplicas int    `json:"connected_replicas"`
	Nodes             int    `json:"n"`
	Faults            int    `json:"f"`
	NumShards         int    `json:"num_shards"`
	NodesPerShard     int    `json:"nodes_per_shard"`
	FaultsPerShard    int    `json:"f_per_shard"`
}

type workflowRecord struct {
	Baseline          string  `json:"baseline"`
	L2ShardID         string  `json:"l2_shard_id,omitempty"`
	SharPerShardID    string  `json:"sharper_shard_id,omitempty"`
	RunID             string  `json:"run_id"`
	WorkflowID        string  `json:"workflow_id"`
	ClientID          string  `json:"client_id"`
	StartedAt         string  `json:"started_at"`
	CompletedAt       string  `json:"completed_at"`
	Success           bool    `json:"success"`
	EndToEndLatencyMs float64 `json:"end_to_end_latency_ms"`
	L2ExecutionMs     float64 `json:"l2_execution_latency_ms,omitempty"`
	L1SettlementMs    float64 `json:"l1_settlement_latency_ms,omitempty"`
	CommitBlockHeight int64   `json:"commit_block_height,omitempty"`
	CommitTxHash      string  `json:"commit_tx_hash,omitempty"`
	Error             string  `json:"error,omitempty"`
}

type stepRecord struct {
	Baseline   string  `json:"baseline"`
	WorkflowID string  `json:"workflow_id"`
	Step       string  `json:"step"`
	Method     string  `json:"method"`
	Path       string  `json:"path"`
	StatusCode int     `json:"status_code"`
	LatencyMs  float64 `json:"latency_ms"`
	Success    bool    `json:"success"`
	Error      string  `json:"error,omitempty"`
}

type summary struct {
	Baseline                  string  `json:"baseline"`
	Nodes                     int     `json:"n_nodes"`
	TotalNodes                int     `json:"total_nodes"`
	Faults                    int     `json:"f_faults"`
	NumShards                 int     `json:"num_shards,omitempty"`
	NodesPerShard             int     `json:"nodes_per_shard,omitempty"`
	FaultsPerShard            int     `json:"f_faults_per_shard,omitempty"`
	Concurrency               int     `json:"concurrency"`
	RequestedWorkflows        int     `json:"requested_workflows"`
	CommittedWorkflows        int     `json:"committed_workflows"`
	FailedWorkflows           int     `json:"failed_workflows"`
	SuccessRatePct            float64 `json:"success_rate_pct"`
	ElapsedSeconds            float64 `json:"elapsed_seconds"`
	CommittedThroughputPerSec float64 `json:"committed_throughput_workflows_per_sec"`
	AvgEndToEndLatencyMs      float64 `json:"avg_end_to_end_latency_ms"`
	MinEndToEndLatencyMs      float64 `json:"min_end_to_end_latency_ms"`
	P50EndToEndLatencyMs      float64 `json:"p50_end_to_end_latency_ms"`
	P95EndToEndLatencyMs      float64 `json:"p95_end_to_end_latency_ms"`
	P99EndToEndLatencyMs      float64 `json:"p99_end_to_end_latency_ms"`
	MaxEndToEndLatencyMs      float64 `json:"max_end_to_end_latency_ms"`
	AvgL2ExecutionLatencyMs   float64 `json:"avg_l2_execution_latency_ms,omitempty"`
	P50L2ExecutionLatencyMs   float64 `json:"p50_l2_execution_latency_ms,omitempty"`
	P95L2ExecutionLatencyMs   float64 `json:"p95_l2_execution_latency_ms,omitempty"`
	P99L2ExecutionLatencyMs   float64 `json:"p99_l2_execution_latency_ms,omitempty"`
	AvgL1SettlementLatencyMs  float64 `json:"avg_l1_settlement_latency_ms,omitempty"`
	P50L1SettlementLatencyMs  float64 `json:"p50_l1_settlement_latency_ms,omitempty"`
	P95L1SettlementLatencyMs  float64 `json:"p95_l1_settlement_latency_ms,omitempty"`
	P99L1SettlementLatencyMs  float64 `json:"p99_l1_settlement_latency_ms,omitempty"`
}

type workflowOutput struct {
	Workflow workflowRecord
	Steps    []stepRecord
}

type proposedTarget struct {
	BaseURL     string
	ClientGroup string
}

func main() {
	methodFlag := flag.String("method", "pbft", "System to benchmark: pbft, sharper, or proposed")
	baseURLFlag := flag.String("url", "http://127.0.0.1:8080", "HTTP endpoint base URL")
	shardID := flag.Int("shard-id", 0, "SharPer shard ID, or -1 to distribute workflows across all shards")
	nodeCount := flag.Int("nodes", 0, "Expected baseline replica count or proposed L1 validator count")
	shardCount := flag.Int("shards", 0, "Expected SharPer shard count or proposed L2 shard count")
	workflows := flag.Int("n", 100, "Number of full workflows to run")
	concurrency := flag.Int("concurrency", 1, "Number of concurrent workflows")
	timeout := flag.Duration("timeout", 11*time.Minute, "HTTP client timeout per workflow request")
	packageID := flag.String("pkg", "PKG-001", "Package ID used by each workflow")
	signature := flag.String("sig", "sig_acme_electronics_001", "Package signature used by each workflow")
	operatorID := flag.String("operator", "OPR-001", "Operator ID used to start each session")
	courierID := flag.String("courier", "CUR-001", "Courier ID used to label each session")
	outDir := flag.String("out-dir", "./records", "Directory for benchmark output files")
	flag.Parse()

	if *workflows < 1 {
		fatalf("-n must be at least 1")
	}
	if *concurrency < 1 {
		fatalf("-concurrency must be at least 1")
	}
	if *timeout <= 0 {
		fatalf("-timeout must be greater than zero")
	}
	method := strings.ToLower(strings.TrimSpace(*methodFlag))
	if method != "pbft" && method != "sharper" && method != "proposed" {
		fatalf("-method must be pbft, sharper, or proposed")
	}
	if *shardID < -1 || (*shardID == -1 && method != "sharper") {
		fatalf("-shard-id must be non-negative or -1 for SharPer")
	}
	if *packageID == "" || *signature == "" || *operatorID == "" || *courierID == "" {
		fatalf("package, signature, operator, and courier values must not be empty")
	}

	baseURL, err := parseBaseURL(*baseURLFlag)
	if err != nil {
		fatalf("invalid -url: %v", err)
	}
	var proposedTargets []proposedTarget
	if method == "proposed" {
		if *shardCount < 0 || *shardCount > 52 {
			fatalf("-shards must be between 0 and 52")
		}
		proposedTargets = make([]proposedTarget, 0, *shardCount)
		for shardIndex := 0; shardIndex < *shardCount; shardIndex++ {
			target, err := proposedShardTarget(baseURL, shardIndex)
			if err != nil {
				fatalf("cannot configure proposed shard %d: %v", shardIndex, err)
			}
			proposedTargets = append(proposedTargets, target)
		}
	}

	transport := &http.Transport{
		MaxIdleConns:        max(32, *concurrency*2),
		MaxIdleConnsPerHost: max(32, *concurrency*2),
		MaxConnsPerHost:     max(0, *concurrency),
		IdleConnTimeout:     90 * time.Second,
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: *timeout}

	health, err := checkGateway(httpClient, baseURL, method)
	if err != nil {
		fatalf("%s HTTP service check failed: %v", method, err)
	}
	nodes, faults := health.Nodes, health.Faults
	nodesPerShard, faultsPerShard, shards := 0, 0, health.NumShards
	if method == "sharper" {
		nodesPerShard, faultsPerShard = health.NodesPerShard, health.FaultsPerShard
		nodes, faults = shards*nodesPerShard, faultsPerShard
		if *shardCount > 0 && shards != *shardCount {
			fatalf("SharPer gateway reports %d shards, expected %d", shards, *shardCount)
		}
		if *shardID >= shards {
			fatalf("SharPer shard ID %d is outside the configured %d shards", *shardID, shards)
		}
	}
	if method == "proposed" {
		shards = *shardCount
	}
	if method == "pbft" || method == "sharper" {
		if nodes <= 0 {
			fatalf("%s health response did not report its replica topology", method)
		}
		if *nodeCount > 0 && nodes != *nodeCount {
			fatalf("%s gateway reports %d replicas, expected %d", method, nodes, *nodeCount)
		}
		deadline := time.Now().Add(30 * time.Second)
		for health.ConnectedReplicas < nodes && time.Now().Before(deadline) {
			time.Sleep(250 * time.Millisecond)
			health, err = checkGateway(httpClient, baseURL, method)
			if err != nil {
				fatalf("%s HTTP service check failed: %v", method, err)
			}
		}
		if health.ConnectedReplicas != nodes {
			fatalf("%s gateway has %d connected replicas, expected %d", method, health.ConnectedReplicas, nodes)
		}
	}
	if nodes == 0 {
		nodes = *nodeCount
	}
	if method == "proposed" && nodes > 0 {
		faults = (nodes - 1) / 3
	}

	if err := os.MkdirAll(*outDir, 0755); err != nil {
		fatalf("create output directory: %v", err)
	}
	runID := time.Now().UTC().Format("20060102T150405.000000000Z")
	workers := min(*concurrency, *workflows)

	fmt.Println("========================================")
	fmt.Printf(" %s HTTP END-TO-END BENCHMARK\n", strings.ToUpper(method))
	fmt.Println("========================================")
	fmt.Printf("Endpoint:    %s\n", baseURL)
	if method == "proposed" {
		fmt.Printf("Total nodes: %d, L1 validators=%d, L2 shards=%d\n", nodes+shards, nodes, shards)
	} else if method == "sharper" {
		routing := strconv.Itoa(*shardID)
		if *shardID == -1 {
			routing = "all (round-robin)"
		}
		fmt.Printf("SharPer shards=%d, nodes per shard=%d, f per shard=%d, connected=%d, routing=%s\n",
			shards, nodesPerShard, faultsPerShard, health.ConnectedReplicas, routing)
	} else {
		fmt.Printf("Cluster:     n=%d, f=%d, connected=%d\n", nodes, faults, health.ConnectedReplicas)
	}
	fmt.Printf("Workflows:   %d\n", *workflows)
	fmt.Printf("Concurrency: %d\n", workers)
	fmt.Printf("Client path: HTTP JSON -> %s service -> persisted/settled response\n", method)
	fmt.Println("========================================")

	jobs := make(chan int, *workflows)
	for i := 1; i <= *workflows; i++ {
		jobs <- i
	}
	close(jobs)

	outputs := make(chan workflowOutput, *workflows)
	var wg sync.WaitGroup
	start := time.Now()
	for workerID := 1; workerID <= workers; workerID++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			clientID := fmt.Sprintf("bench-%s-worker-%04d", method, workerID)
			for workflowNumber := range jobs {
				workflowURL := baseURL
				workflowShard := *shardID
				clientGroup := ""
				if method == "sharper" && workflowShard == -1 {
					workflowShard = (workflowNumber - 1) % shards
				} else if len(proposedTargets) > 0 {
					target := proposedTargets[(workflowNumber-1)%len(proposedTargets)]
					workflowURL = target.BaseURL
					clientGroup = target.ClientGroup
				}
				outputs <- runWorkflow(
					httpClient,
					workflowURL,
					method,
					workflowShard,
					clientGroup,
					runID,
					workflowNumber,
					clientID,
					*packageID,
					*signature,
					*operatorID,
					*courierID,
				)
			}
		}(workerID)
	}
	wg.Wait()
	close(outputs)
	elapsed := time.Since(start)

	workflowRows := make([]workflowRecord, 0, *workflows)
	stepRows := make([]stepRecord, 0, *workflows*6)
	for output := range outputs {
		workflowRows = append(workflowRows, output.Workflow)
		stepRows = append(stepRows, output.Steps...)
	}
	sort.Slice(workflowRows, func(i, j int) bool { return workflowRows[i].WorkflowID < workflowRows[j].WorkflowID })
	sort.Slice(stepRows, func(i, j int) bool {
		if stepRows[i].WorkflowID == stepRows[j].WorkflowID {
			return stepOrder(stepRows[i].Step) < stepOrder(stepRows[j].Step)
		}
		return stepRows[i].WorkflowID < stepRows[j].WorkflowID
	})

	resultSummary := summarize(method, nodes, faults, shards, nodesPerShard, faultsPerShard, workers, workflowRows, elapsed)
	topology := fmt.Sprintf("n%d", nodes)
	if method == "proposed" {
		topology = fmt.Sprintf("n%d_l2n%d", nodes, shards)
	}
	stem := fmt.Sprintf("e2e_%s_%s_c%d_%s", method, topology, workers, time.Now().UTC().Format("20060102_150405"))
	workflowPath := filepath.Join(*outDir, stem+"_workflows.csv")
	stepsPath := filepath.Join(*outDir, stem+"_steps.csv")
	summaryPath := filepath.Join(*outDir, stem+"_summary.json")
	if err := writeWorkflowsCSV(workflowPath, workflowRows); err != nil {
		fatalf("write workflow CSV: %v", err)
	}
	if err := writeStepsCSV(stepsPath, stepRows); err != nil {
		fatalf("write step CSV: %v", err)
	}
	if err := writeJSON(summaryPath, resultSummary); err != nil {
		fatalf("write summary JSON: %v", err)
	}

	fmt.Printf("Committed: %d/%d workflows | committed throughput: %.2f workflows/s | elapsed: %.2fs\n",
		resultSummary.CommittedWorkflows, resultSummary.RequestedWorkflows,
		resultSummary.CommittedThroughputPerSec, resultSummary.ElapsedSeconds)
	fmt.Printf("Initial request to final committed response (successful workflows, ms): avg=%.3f p50=%.3f p95=%.3f p99=%.3f\n",
		resultSummary.AvgEndToEndLatencyMs, resultSummary.P50EndToEndLatencyMs,
		resultSummary.P95EndToEndLatencyMs, resultSummary.P99EndToEndLatencyMs)
	if method == "proposed" {
		fmt.Printf("Proposed phases (successful workflows, ms): L2 avg=%.3f, L1 settlement avg=%.3f\n",
			resultSummary.AvgL2ExecutionLatencyMs, resultSummary.AvgL1SettlementLatencyMs)
	}
	fmt.Printf("Workflow CSV: %s\nStep CSV:     %s\nSummary JSON: %s\n", workflowPath, stepsPath, summaryPath)
}

func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("expected an absolute http or https URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func proposedShardTarget(baseURL string, shardIndex int) (proposedTarget, error) {
	if shardIndex < 0 || shardIndex >= 52 {
		return proposedTarget{}, errors.New("shard index must be between 0 and 51")
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return proposedTarget{}, err
	}
	if u.Port() == "" {
		return proposedTarget{}, errors.New("proposed shard URLs must include a base port")
	}
	basePort, err := strconv.Atoi(u.Port())
	if err != nil || basePort < 1 || basePort+shardIndex > 65535 {
		return proposedTarget{}, errors.New("proposed shard URL has an invalid base port")
	}
	u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(basePort+shardIndex))
	u.RawQuery = ""
	u.Fragment = ""
	return proposedTarget{
		BaseURL:     strings.TrimRight(u.String(), "/"),
		ClientGroup: "group-" + shardSuffix(shardIndex),
	}, nil
}

func shardSuffix(index int) string {
	var suffix []byte
	for index >= 0 {
		suffix = append(suffix, byte('a'+index%26))
		index = index/26 - 1
	}
	for left, right := 0, len(suffix)-1; left < right; left, right = left+1, right-1 {
		suffix[left], suffix[right] = suffix[right], suffix[left]
	}
	return string(suffix)
}

func checkGateway(client *http.Client, baseURL, method string) (gatewayHealth, error) {
	var health gatewayHealth
	path := "/health"
	if method == "proposed" {
		path = "/info"
	}
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		return health, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return health, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return health, fmt.Errorf("GET %s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if method == "proposed" {
		return health, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		return health, fmt.Errorf("decode /health response: %w", err)
	}
	if health.Status != "ok" {
		return health, fmt.Errorf("gateway reported status %q", health.Status)
	}
	return health, nil
}

func workflowPackageID(method, basePackageID string, workflowNumber int) string {
	if method != "proposed" {
		return basePackageID
	}
	return fmt.Sprintf("%s-E%06d", basePackageID, workflowNumber)
}

func runWorkflow(
	client *http.Client,
	baseURL string,
	method string,
	shardID int,
	clientGroup string,
	runID string,
	workflowNumber int,
	clientID string,
	packageID string,
	signature string,
	operatorID string,
	courierID string,
) workflowOutput {
	workflowID := fmt.Sprintf("%s-w%06d", runID, workflowNumber)
	packageID = workflowPackageID(method, packageID, workflowNumber)
	started := time.Now()
	record := workflowRecord{
		Baseline:   method,
		L2ShardID:  strings.Replace(clientGroup, "group-", "shard-", 1),
		RunID:      runID,
		WorkflowID: workflowID,
		ClientID:   clientID,
		StartedAt:  started.UTC().Format(time.RFC3339Nano),
	}
	if method == "sharper" {
		record.SharPerShardID = strconv.Itoa(shardID)
	}
	steps := make([]stepRecord, 0, 6)
	finish := func(success bool, err error) workflowOutput {
		completed := time.Now()
		record.CompletedAt = completed.UTC().Format(time.RFC3339Nano)
		record.EndToEndLatencyMs = round3(float64(completed.Sub(started).Microseconds()) / 1000)
		record.Success = success
		if err != nil {
			record.Error = err.Error()
		}
		return workflowOutput{Workflow: record, Steps: steps}
	}
	request := func(stepName, key, httpMethod, path, body string) ([]byte, float64, error) {
		reqID := fmt.Sprintf("%s-%s", workflowID, key)
		status, responseBody, latency, err := doRequest(client, baseURL, httpMethod, path, body, clientID, reqID, method, shardID, clientGroup)
		row := stepRecord{
			Baseline:   method,
			WorkflowID: workflowID,
			Step:       stepName,
			Method:     httpMethod,
			Path:       path,
			StatusCode: status,
			LatencyMs:  latency,
			Success:    err == nil,
		}
		if err != nil {
			row.Error = err.Error()
		}
		steps = append(steps, row)
		return responseBody, latency, err
	}

	startBody, _, err := request("Start Session", "start", http.MethodPost, "/session/start", fmt.Sprintf(`{"operator_id":%q}`, operatorID))
	if err != nil {
		return finish(false, fmt.Errorf("start session: %w", err))
	}
	var startResponse struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(startBody, &startResponse); err != nil || startResponse.SessionID == "" {
		return finish(false, errors.New("start session: response has no session_id"))
	}
	sessionPath := "/session/" + url.PathEscape(startResponse.SessionID)

	if _, _, err := request("Scan Package", "scan", http.MethodPost, sessionPath+"/scan", fmt.Sprintf(`{"package_id":%q}`, packageID)); err != nil {
		return finish(false, fmt.Errorf("scan package: %w", err))
	}
	if _, _, err := request("Validate Package", "validate", http.MethodPost, sessionPath+"/validate", fmt.Sprintf(`{"package_id":%q,"signature":%q}`, packageID, signature)); err != nil {
		return finish(false, fmt.Errorf("validate package: %w", err))
	}
	if _, _, err := request("Quality Check", "qc", http.MethodPost, sessionPath+"/qc", `{"passed":true,"issues":[]}`); err != nil {
		return finish(false, fmt.Errorf("quality check: %w", err))
	}
	if _, _, err := request("Label Package", "label", http.MethodPost, sessionPath+"/label", fmt.Sprintf(`{"courier_id":%q}`, courierID)); err != nil {
		return finish(false, fmt.Errorf("label package: %w", err))
	}
	if method == "proposed" {
		record.L2ExecutionMs = round3(float64(time.Since(started).Microseconds()) / 1000)
	}
	commitStarted := time.Now()
	commitBody, _, err := request("Commit Session", "commit", http.MethodPost, sessionPath+"/commit", `{}`)
	if err != nil {
		return finish(false, fmt.Errorf("commit session: %w", err))
	}
	var commitResponse struct {
		TxHash      string `json:"tx_hash"`
		BlockHeight int64  `json:"block_height"`
	}
	if err := json.Unmarshal(commitBody, &commitResponse); err != nil {
		return finish(false, fmt.Errorf("commit session: decode response: %w", err))
	}
	if commitResponse.TxHash == "" || commitResponse.BlockHeight <= 0 {
		return finish(false, errors.New("commit session: response does not contain a committed tx_hash and block_height"))
	}
	if method == "proposed" {
		record.L1SettlementMs = round3(float64(time.Since(commitStarted).Microseconds()) / 1000)
	}
	record.CommitTxHash = commitResponse.TxHash
	record.CommitBlockHeight = commitResponse.BlockHeight
	return finish(true, nil)
}

func doRequest(client *http.Client, baseURL, httpMethod, path, body, clientID, requestID, baseline string, shardID int, clientGroup string) (int, []byte, float64, error) {
	req, err := http.NewRequest(httpMethod, baseURL+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-ID", clientID)
	req.Header.Set("X-Request-ID", requestID)
	if baseline == "sharper" {
		req.Header.Set("X-Shard-ID", strconv.Itoa(shardID))
	}
	if baseline == "proposed" && clientGroup != "" {
		req.Header.Set("X-Client-Group", clientGroup)
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, round3(float64(time.Since(start).Microseconds()) / 1000), err
	}
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(resp.Body)
	latency := round3(float64(time.Since(start).Microseconds()) / 1000)
	if readErr != nil {
		return resp.StatusCode, responseBody, latency, fmt.Errorf("read response body: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, responseBody, latency, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(responseBody)))
	}
	return resp.StatusCode, responseBody, latency, nil
}

func summarize(method string, nodes, faults, shards, nodesPerShard, faultsPerShard, concurrency int, rows []workflowRecord, elapsed time.Duration) summary {
	s := summary{
		Baseline:           method,
		Nodes:              nodes,
		TotalNodes:         nodes,
		Faults:             faults,
		NumShards:          shards,
		NodesPerShard:      nodesPerShard,
		FaultsPerShard:     faultsPerShard,
		Concurrency:        concurrency,
		RequestedWorkflows: len(rows),
		ElapsedSeconds:     round3(elapsed.Seconds()),
	}
	if method == "proposed" {
		s.TotalNodes += shards
	}
	latencies := make([]float64, 0, len(rows))
	l2Latencies := make([]float64, 0, len(rows))
	l1Latencies := make([]float64, 0, len(rows))
	for _, row := range rows {
		if row.Success {
			s.CommittedWorkflows++
			latencies = append(latencies, row.EndToEndLatencyMs)
			if method == "proposed" {
				l2Latencies = append(l2Latencies, row.L2ExecutionMs)
				l1Latencies = append(l1Latencies, row.L1SettlementMs)
			}
		}
	}
	s.FailedWorkflows = s.RequestedWorkflows - s.CommittedWorkflows
	if s.RequestedWorkflows > 0 {
		s.SuccessRatePct = round3(float64(s.CommittedWorkflows) / float64(s.RequestedWorkflows) * 100)
	}
	if elapsed > 0 {
		s.CommittedThroughputPerSec = round3(float64(s.CommittedWorkflows) / elapsed.Seconds())
	}
	if len(latencies) > 0 {
		sort.Float64s(latencies)
		var total float64
		for _, value := range latencies {
			total += value
		}
		s.AvgEndToEndLatencyMs = round3(total / float64(len(latencies)))
		s.MinEndToEndLatencyMs = latencies[0]
		s.P50EndToEndLatencyMs = percentile(latencies, 0.50)
		s.P95EndToEndLatencyMs = percentile(latencies, 0.95)
		s.P99EndToEndLatencyMs = percentile(latencies, 0.99)
		s.MaxEndToEndLatencyMs = latencies[len(latencies)-1]
	}
	if method == "proposed" {
		s.AvgL2ExecutionLatencyMs, s.P50L2ExecutionLatencyMs, s.P95L2ExecutionLatencyMs, s.P99L2ExecutionLatencyMs = latencyStats(l2Latencies)
		s.AvgL1SettlementLatencyMs, s.P50L1SettlementLatencyMs, s.P95L1SettlementLatencyMs, s.P99L1SettlementLatencyMs = latencyStats(l1Latencies)
	}
	return s
}

func latencyStats(values []float64) (avg, p50, p95, p99 float64) {
	if len(values) == 0 {
		return 0, 0, 0, 0
	}
	sort.Float64s(values)
	var total float64
	for _, value := range values {
		total += value
	}
	return round3(total / float64(len(values))), percentile(values, 0.50), percentile(values, 0.95), percentile(values, 0.99)
}

func percentile(sortedValues []float64, p float64) float64 {
	if len(sortedValues) == 0 {
		return 0
	}
	index := int(math.Ceil(p*float64(len(sortedValues)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sortedValues) {
		index = len(sortedValues) - 1
	}
	return sortedValues[index]
}

func stepOrder(step string) int {
	for i, name := range []string{"Start Session", "Scan Package", "Validate Package", "Quality Check", "Label Package", "Commit Session"} {
		if step == name {
			return i
		}
	}
	return len(step)
}

func writeWorkflowsCSV(path string, rows []workflowRecord) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	w := csv.NewWriter(file)
	defer w.Flush()
	if err := w.Write([]string{"baseline", "l2_shard_id", "run_id", "workflow_id", "client_id", "started_at", "completed_at", "success", "initial_request_to_final_commit_ms", "l2_execution_latency_ms", "l1_settlement_latency_ms", "commit_block_height", "commit_tx_hash", "error", "sharper_shard_id"}); err != nil {
		return err
	}
	for _, row := range rows {
		if err := w.Write([]string{
			row.Baseline, row.L2ShardID, row.RunID, row.WorkflowID, row.ClientID, row.StartedAt, row.CompletedAt,
			strconv.FormatBool(row.Success), strconv.FormatFloat(row.EndToEndLatencyMs, 'f', 3, 64),
			strconv.FormatFloat(row.L2ExecutionMs, 'f', 3, 64), strconv.FormatFloat(row.L1SettlementMs, 'f', 3, 64),
			strconv.FormatInt(row.CommitBlockHeight, 10), row.CommitTxHash, row.Error, row.SharPerShardID,
		}); err != nil {
			return err
		}
	}
	return w.Error()
}

func writeStepsCSV(path string, rows []stepRecord) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	w := csv.NewWriter(file)
	defer w.Flush()
	if err := w.Write([]string{"baseline", "workflow_id", "step", "method", "path", "status_code", "latency_ms", "success", "error"}); err != nil {
		return err
	}
	for _, row := range rows {
		if err := w.Write([]string{
			row.Baseline, row.WorkflowID, row.Step, row.Method, row.Path, strconv.Itoa(row.StatusCode),
			strconv.FormatFloat(row.LatencyMs, 'f', 3, 64), strconv.FormatBool(row.Success), row.Error,
		}); err != nil {
			return err
		}
	}
	return w.Error()
}

func writeJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0644)
}

func round3(value float64) float64 {
	return math.Round(value*1000) / 1000
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
