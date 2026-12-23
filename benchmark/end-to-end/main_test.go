package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSummarizeCountsOnlyCommittedWorkflowsForLatencyAndThroughput(t *testing.T) {
	rows := []workflowRecord{
		{Success: true, EndToEndLatencyMs: 100},
		{Success: false, EndToEndLatencyMs: 900},
		{Success: true, EndToEndLatencyMs: 300},
	}

	got := summarize("pbft", 4, 1, 0, 0, 0, 2, rows, 2*time.Second)
	if got.RequestedWorkflows != 3 || got.CommittedWorkflows != 2 || got.FailedWorkflows != 1 {
		t.Fatalf("unexpected workflow counts: %+v", got)
	}
	if got.CommittedThroughputPerSec != 1 {
		t.Fatalf("committed throughput = %v, want 1 workflow/s", got.CommittedThroughputPerSec)
	}
	if got.AvgEndToEndLatencyMs != 200 || got.P50EndToEndLatencyMs != 100 || got.P95EndToEndLatencyMs != 300 {
		t.Fatalf("unexpected successful workflow latency stats: %+v", got)
	}
}

func TestParseBaseURL(t *testing.T) {
	got, err := parseBaseURL("http://127.0.0.1:8080/")
	if err != nil {
		t.Fatal(err)
	}
	if got != "http://127.0.0.1:8080" {
		t.Fatalf("base URL = %q", got)
	}
	if _, err := parseBaseURL("127.0.0.1:8080"); err == nil {
		t.Fatal("expected a relative URL to be rejected")
	}
}

func TestProposedShardTargetMapsEachIndexToPortAndClientGroup(t *testing.T) {
	first, err := proposedShardTarget("http://127.0.0.1:7000", 0)
	if err != nil {
		t.Fatal(err)
	}
	last, err := proposedShardTarget("http://127.0.0.1:7000", 5)
	if err != nil {
		t.Fatal(err)
	}
	if first.BaseURL != "http://127.0.0.1:7000" || first.ClientGroup != "group-a" {
		t.Fatalf("unexpected first shard target: %+v", first)
	}
	if last.BaseURL != "http://127.0.0.1:7005" || last.ClientGroup != "group-f" {
		t.Fatalf("unexpected sixth shard target: %+v", last)
	}
	final, err := proposedShardTarget("http://127.0.0.1:7000", 19)
	if err != nil {
		t.Fatal(err)
	}
	if final.BaseURL != "http://127.0.0.1:7019" || final.ClientGroup != "group-t" {
		t.Fatalf("unexpected twentieth shard target: %+v", final)
	}
	firstMultiLetter, err := proposedShardTarget("http://127.0.0.1:7000", 26)
	if err != nil {
		t.Fatal(err)
	}
	if firstMultiLetter.BaseURL != "http://127.0.0.1:7026" || firstMultiLetter.ClientGroup != "group-aa" {
		t.Fatalf("unexpected twenty-seventh shard target: %+v", firstMultiLetter)
	}
	last, err = proposedShardTarget("http://127.0.0.1:7000", 51)
	if err != nil {
		t.Fatal(err)
	}
	if last.BaseURL != "http://127.0.0.1:7051" || last.ClientGroup != "group-az" {
		t.Fatalf("unexpected fifty-second shard target: %+v", last)
	}
	if _, err := proposedShardTarget("http://127.0.0.1:7000", 52); err == nil {
		t.Fatal("expected shard index 52 to be rejected")
	}
}

func TestWorkflowPackageIDIsUniqueForProposedWorkflows(t *testing.T) {
	if got := workflowPackageID("proposed", "PKG-001", 42); got != "PKG-001-E000042" {
		t.Fatalf("proposed package ID = %q, want PKG-001-E000042", got)
	}
	if got := workflowPackageID("pbft", "PKG-001", 42); got != "PKG-001" {
		t.Fatalf("PBFT package ID = %q, want PKG-001", got)
	}
	if got := workflowPackageID("sharper", "PKG-001", 42); got != "PKG-001" {
		t.Fatalf("SharPer package ID = %q, want PKG-001", got)
	}
}

func TestProposedSummaryKeepsL2SettlementAndTotalMetricsSeparate(t *testing.T) {
	rows := []workflowRecord{
		{Success: true, EndToEndLatencyMs: 140, L2ExecutionMs: 90, L1SettlementMs: 50},
		{Success: true, EndToEndLatencyMs: 200, L2ExecutionMs: 120, L1SettlementMs: 80},
		{Success: false, EndToEndLatencyMs: 500, L2ExecutionMs: 400, L1SettlementMs: 100},
	}

	got := summarize("proposed", 4, 1, 2, 0, 0, 1, rows, 2*time.Second)
	if got.NumShards != 2 || got.Nodes != 4 || got.TotalNodes != 6 || got.Faults != 1 {
		t.Fatalf("unexpected proposed topology metadata: %+v", got)
	}
	if got.AvgEndToEndLatencyMs != 170 || got.AvgL2ExecutionLatencyMs != 105 || got.AvgL1SettlementLatencyMs != 65 {
		t.Fatalf("phase and full-workflow metrics were not kept separate: %+v", got)
	}
}

func TestRunWorkflowSendsTheSixHTTPRequestsInOrder(t *testing.T) {
	wantPaths := []string{
		"/session/start",
		"/session/SES-test/scan",
		"/session/SES-test/validate",
		"/session/SES-test/qc",
		"/session/SES-test/label",
		"/session/SES-test/commit",
	}
	gotPaths := make([]string, 0, len(wantPaths))
	gotRequestIDs := make([]string, 0, len(wantPaths))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		gotPaths = append(gotPaths, r.URL.Path)
		gotRequestIDs = append(gotRequestIDs, r.Header.Get("X-Request-ID"))
		if r.Header.Get("X-Client-ID") != "bench-worker" {
			t.Errorf("unexpected X-Client-ID %q", r.Header.Get("X-Client-ID"))
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/session/start":
			fmt.Fprint(w, `{"session_id":"SES-test"}`)
		case "/session/SES-test/commit":
			fmt.Fprint(w, `{"tx_hash":"tx-test","block_height":7}`)
		default:
			fmt.Fprint(w, `{"message":"ok"}`)
		}
	}))
	defer server.Close()

	output := runWorkflow(server.Client(), server.URL, "pbft", 0, "", "run", 1, "bench-worker", "PKG-001", "sig", "OPR-001", "CUR-001")
	if !output.Workflow.Success {
		t.Fatalf("workflow failed: %s", output.Workflow.Error)
	}
	if output.Workflow.CommitTxHash != "tx-test" || output.Workflow.CommitBlockHeight != 7 {
		t.Fatalf("unexpected commit details: %+v", output.Workflow)
	}
	if len(output.Steps) != len(wantPaths) {
		t.Fatalf("recorded %d steps, want %d", len(output.Steps), len(wantPaths))
	}
	if !reflect.DeepEqual(gotPaths, wantPaths) {
		t.Fatalf("request paths = %#v, want %#v", gotPaths, wantPaths)
	}
	seenIDs := make(map[string]bool, len(gotRequestIDs))
	for _, requestID := range gotRequestIDs {
		if requestID == "" || seenIDs[requestID] || !strings.HasPrefix(requestID, "run-w000001-") {
			t.Fatalf("invalid or duplicate request ID %q", requestID)
		}
		seenIDs[requestID] = true
	}
}

func TestRunWorkflowDoesNotCountUncommittedResponseAsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/session/start" {
			fmt.Fprint(w, `{"session_id":"SES-test"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/commit") {
			fmt.Fprint(w, `{"tx_hash":"","block_height":0}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	output := runWorkflow(server.Client(), server.URL, "pbft", 0, "", "run", 1, "bench-worker", "PKG-001", "sig", "OPR-001", "CUR-001")
	if output.Workflow.Success {
		t.Fatal("workflow with no commit proof was counted as successful")
	}
	if !strings.Contains(output.Workflow.Error, "does not contain a committed") {
		t.Fatalf("unexpected error: %s", output.Workflow.Error)
	}
}

func TestProposedWorkflowReportsL2AndL1PhaseLatencies(t *testing.T) {
	var packageIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/session/start" {
			fmt.Fprint(w, `{"session_id":"SES-proposed"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/scan") || strings.HasSuffix(r.URL.Path, "/validate") {
			var request struct {
				PackageID string `json:"package_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode package request: %v", err)
			}
			packageIDs = append(packageIDs, request.PackageID)
		}
		if strings.HasSuffix(r.URL.Path, "/commit") {
			fmt.Fprint(w, `{"tx_hash":"tx-proposed","block_height":8,"status":"committed"}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	output := runWorkflow(server.Client(), server.URL, "proposed", 0, "", "run", 1, "bench-worker", "PKG-001", "sig", "OPR-001", "CUR-001")
	if !output.Workflow.Success {
		t.Fatalf("workflow failed: %s", output.Workflow.Error)
	}
	if output.Workflow.L2ExecutionMs > output.Workflow.EndToEndLatencyMs {
		t.Fatalf("L2 phase exceeds full workflow latency: %+v", output.Workflow)
	}
	if output.Workflow.L1SettlementMs < output.Steps[len(output.Steps)-1].LatencyMs {
		t.Fatalf("L1 settlement latency should include the final commit request: %+v", output.Workflow)
	}
	if !reflect.DeepEqual(packageIDs, []string{"PKG-001-E000001", "PKG-001-E000001"}) {
		t.Fatalf("proposed scan and validation package IDs = %#v, want the workflow-scoped package ID", packageIDs)
	}
}

func TestSharPerRequestsSelectConfiguredShard(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Shard-ID") != "2" {
			t.Errorf("X-Shard-ID = %q, want 2", r.Header.Get("X-Shard-ID"))
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/session/start" {
			fmt.Fprint(w, `{"session_id":"SES-sharper"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/commit") {
			fmt.Fprint(w, `{"tx_hash":"tx-sharper","block_height":9}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	output := runWorkflow(server.Client(), server.URL, "sharper", 2, "", "run", 1, "bench-worker", "PKG-001", "sig", "OPR-001", "CUR-001")
	if !output.Workflow.Success {
		t.Fatalf("workflow failed: %s", output.Workflow.Error)
	}
	if output.Workflow.SharPerShardID != "2" {
		t.Fatalf("recorded SharPer shard = %q, want 2", output.Workflow.SharPerShardID)
	}
}

func TestProposedWorkflowSendsSelectedClientGroup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Client-Group"); got != "group-f" {
			t.Errorf("X-Client-Group = %q, want group-f", got)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/session/start" {
			fmt.Fprint(w, `{"session_id":"SES-proposed-six"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/commit") {
			fmt.Fprint(w, `{"tx_hash":"tx-six","block_height":9}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	output := runWorkflow(server.Client(), server.URL, "proposed", 0, "group-f", "run", 6, "bench-worker", "PKG-001", "sig", "OPR-001", "CUR-001")
	if !output.Workflow.Success {
		t.Fatalf("workflow failed: %s", output.Workflow.Error)
	}
	if output.Workflow.L2ShardID != "shard-f" {
		t.Fatalf("recorded L2 shard = %q, want shard-f", output.Workflow.L2ShardID)
	}
}
