# Classical PBFT Single-Layer Baseline (`baselines/pbft`)

Standalone single-layer classical Practical Byzantine Fault Tolerance (PBFT) baseline implemented in Go (`n >= 3f + 1`) for apples-to-apples journal benchmarking against the client-partitioned two-layer architecture (`layer-1/` + `layer-2/`).

## Key Architectural Properties

- **Single-Layer Direct Consensus**: Every client request traverses the full classical PBFT path (`Request` -> `Pre-Prepare` -> `Prepare` -> `Commit` -> `Reply`) and waits at the client for a safe matching signed-reply quorum before completing.
- **No Optimistic L2 / No Buffering / No Sharding**: Each workflow step (`POST /session/start`, `/session/:id/scan`, `/session/:id/validate`, `/session/:id/qc`, `/session/:id/label`, `/session/:id/commit`) is committed sequentially through PBFT consensus.
- **Configurable cluster sizes** support `n >= 3f + 1`. For `n` replicas, `f = floor((n-1)/3)` and the smallest safe quorum is `floor((n+f)/2)+1`. The end-to-end gateway waits for that matching reply quorum, then confirms that every replica's persisted bbolt sequence includes the request. The benchmark scenarios use `n = 8 (f=2)`, `12 (f=3)`, `16 (f=5)`, `20 (f=6)`, and `24 (f=7)`.
- **Deterministic Embedded Storage (`bbolt`)**: Single `.db` file per replica (`data/node{i}/state.db`) with `Store.GetStorageStats()` exposing both `logical_state_bytes` (raw serialized sessions, packages, and committed tx log) and `disk_bytes` (physical `bbolt` file size on disk).
- **Deterministic Execution & Concurrency Safety**: IDs (`SES-...`, `QC-...`, `LBL-...`, `TRK-...`) and timestamps are derived deterministically from client request metadata so all honest replicas produce identical reply digests. Scanned package state is bound per session so 100 concurrent clients do not collide on `PKG-001`.

## Directory Layout

```text
baselines/pbft/
├── cmd/
│   ├── node/         # PBFT replica daemon + HTTP /health, /status, /metrics/{storage,network}
│   ├── gateway/      # Optional HTTP API gateway routing requests through a PBFT quorum
│   └── benchmark/    # Latency, concurrency sweep, and CSV/JSON benchmark runner
├── pkg/
│   ├── app/          # Domain models, bbolt Store (logical_state_bytes + disk_bytes), deterministic state machine
│   ├── client/       # Persistent TCP multiplexed PBFT client collecting matching replies
│   ├── config/       # Cluster config validation & generator (n=4,7,10,13,16,19)
│   ├── crypto/       # Ed25519 keys/signatures & SHA-256 digests
│   ├── protocol/     # PBFT state machine (PrePrepare, Prepare, Commit, ViewChange, Checkpoint, Reply) + tests
│   └── transport/    # Framed TCP server & non-blocking PeerMesh with byte/message counters
├── configs/          # Cluster config templates & generated docker/host configs
├── scripts/          # Setup, local/Docker launch, smoke test, and benchmark sweep scripts
└── results/          # Output CSV and JSON benchmark records
```

## Quick Start (Linux Host)

### 1. Run Unit & BFT Cluster Tests

```bash
cd baselines/pbft
make tidy
make test
```

### 2. Run with Docker Compose (`n = 4, 7, 10, 13, 16, 19`)

```bash
cd baselines/pbft
./scripts/run-docker.sh -n 4
./scripts/test-workflow.sh
```

To scale to `n = 19` (`f = 6`):

```bash
./scripts/run-docker.sh -n 19
```

### 3. Run Locally Without Docker

```bash
cd baselines/pbft
./scripts/start-local.sh -n 4 --clean
./scripts/test-workflow.sh
./scripts/stop-local.sh
```

## Benchmarking & Output Format

Run 100 iterations sequentially (`concurrency=1`) or a concurrency sweep (e.g., `1,10,25,50,100`):

```bash
cd baselines/pbft
# Single configuration (after starting cluster for N nodes):
./bin/pbft-benchmark -mode=latency -n=100 -nodes=4 -config=./configs/cluster.host.json
./bin/pbft-benchmark -mode=concurrency -n=100 -concurrency=100 -nodes=4 -config=./configs/cluster.host.json

# Full automated sweep across n = 4, 7, 10, 13, 16, 19:
./scripts/run-benchmarks.sh --runtime docker --sizes "4 7 10 13 16 19" -n 100 --sweep "1,10,25,50,100"
```

### Result Schema (`baselines/pbft/results/`)

Each run writes:
- `pbft_n{n}_f{f}_c{c}_{timestamp}.csv`
- `pbft_n{n}_f{f}_c{c}_{timestamp}.json`
- `pbft_n{n}_f{f}_c{c}_{timestamp}_summary.json` (TPS, percentiles, and `replica0_status` storage/network snapshot)

CSV/JSON columns:
`baseline`, `n_nodes`, `f_faults`, `concurrency`, `req_id`, `latency_ms`, `success`, `timestamp`

The PBFT client library latency is $L = t_{\text{res}} - t_{\text{req}}$, ending when the safe matching signed-reply quorum arrives. The end-to-end benchmark measures through the gateway's all-replica bbolt persistence barrier, which checks `last_exec_seq` for the returned PBFT request sequence.
