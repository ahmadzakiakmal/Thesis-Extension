package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

type persistenceStatus struct {
	LastPersistedSeq uint64 `json:"last_persisted_seq"`
}

// persistenceMonitor polls the lightweight bbolt sequence endpoint on every
// replica and lets concurrent gateway requests wait for their own sequence.
type persistenceMonitor struct {
	urls   map[int]string
	client *http.Client

	mu      sync.Mutex
	last    map[int]uint64
	changed chan struct{}

	cancel context.CancelFunc
	done   chan struct{}
}

func newPersistenceMonitor(urls map[int]string) *persistenceMonitor {
	ctx, cancel := context.WithCancel(context.Background())
	monitor := &persistenceMonitor{
		urls: urls,
		client: &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        len(urls) * 2,
				MaxIdleConnsPerHost: 2,
				MaxConnsPerHost:     2,
				IdleConnTimeout:     30 * time.Second,
			},
		},
		last:    make(map[int]uint64, len(urls)),
		changed: make(chan struct{}),
		done:    make(chan struct{}),
		cancel:  cancel,
	}
	go monitor.run(ctx)
	return monitor
}

func (m *persistenceMonitor) run(ctx context.Context) {
	defer close(m.done)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		m.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *persistenceMonitor) poll(ctx context.Context) {
	type result struct {
		id  int
		seq uint64
		ok  bool
	}

	results := make(chan result, len(m.urls))
	var wg sync.WaitGroup
	for id, endpoint := range m.urls {
		id, endpoint := id, endpoint
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				results <- result{id: id}
				return
			}
			resp, err := m.client.Do(req)
			if err != nil {
				results <- result{id: id}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				results <- result{id: id}
				return
			}
			var status persistenceStatus
			if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
				results <- result{id: id}
				return
			}
			results <- result{id: id, seq: status.LastPersistedSeq, ok: true}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	changed := false
	m.mu.Lock()
	for r := range results {
		if !r.ok {
			continue
		}
		if prior, exists := m.last[r.id]; !exists || prior != r.seq {
			m.last[r.id] = r.seq
			changed = true
		}
	}
	if changed {
		close(m.changed)
		m.changed = make(chan struct{})
	}
	m.mu.Unlock()
}

func (m *persistenceMonitor) Wait(ctx context.Context, seq uint64) error {
	for {
		m.mu.Lock()
		missing := make([]int, 0)
		for id := range m.urls {
			if m.last[id] < seq {
				missing = append(missing, id)
			}
		}
		changed := m.changed
		m.mu.Unlock()
		if len(missing) == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			sort.Ints(missing)
			return fmt.Errorf("waiting for all %d replicas to persist sequence %d, still waiting for replica IDs %v: %w", len(m.urls), seq, missing, ctx.Err())
		case <-changed:
		case <-m.done:
			return fmt.Errorf("persistence monitor stopped before sequence %d reached all replicas", seq)
		}
	}
}

func (m *persistenceMonitor) Close() {
	m.cancel()
	<-m.done
	if transport, ok := m.client.Transport.(*http.Transport); ok {
		transport.CloseIdleConnections()
	}
}
