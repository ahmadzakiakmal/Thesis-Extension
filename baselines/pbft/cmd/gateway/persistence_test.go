package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersistenceMonitorWaitsForEveryReplica(t *testing.T) {
	var seq0 atomic.Uint64
	var seq1 atomic.Uint64
	servers := []*httptest.Server{
		httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"last_persisted_seq":%d}`, seq0.Load())
		})),
		httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"last_persisted_seq":%d}`, seq1.Load())
		})),
	}
	defer func() {
		for _, server := range servers {
			server.Close()
		}
	}()

	monitor := newPersistenceMonitor(map[int]string{0: servers[0].URL, 1: servers[1].URL})
	defer monitor.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	go func() {
		time.Sleep(100 * time.Millisecond)
		seq0.Store(7)
		time.Sleep(150 * time.Millisecond)
		seq1.Store(7)
	}()

	if err := monitor.Wait(ctx, 7); err != nil {
		t.Fatalf("Wait() returned an error before both replicas persisted: %v", err)
	}
}

func TestPersistenceMonitorReportsMissingReplicasOnTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"last_persisted_seq":2}`)
	}))
	defer server.Close()

	monitor := newPersistenceMonitor(map[int]string{3: server.URL})
	defer monitor.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := monitor.Wait(ctx, 3); err == nil {
		t.Fatal("Wait() succeeded while the replica was behind")
	}
}
