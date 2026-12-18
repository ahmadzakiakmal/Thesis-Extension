# Implementation Plan: Standalone SharPer Committee-Sharded BFT Baseline (`baselines/sharper/`)

## Goal Description

Add a standalone **SharPer** committee-sharded Byzantine Fault Tolerant (BFT) baseline (Amiri et al., *ACM SIGMOD '21*, [sharper_journal.pdf](file:///Users/adyahoo/Documents/Work/Asisten%20Pak%20Guntur/Cross-Shard-BFT/Thesis-Extension/baselines/sharper/docs/sharper_journal.pdf)) under `baselines/sharper/` for apples-to-apples journal benchmarking against `layer-1/` + `layer-2/` and [baselines/pbft/](file:///Users/adyahoo/Documents/Work/Asisten%20Pak%20Guntur/Cross-Shard-BFT/Thesis-Extension/baselines/pbft/).

### Existing State Check
- `baselines/sharper/` **already exists** and currently contains only `baselines/sharper/docs/sharper_journal.pdf`.
- All existing files in `layer-1/`, `layer-2/`, `benchmark/`, and `baselines/pbft/` will remain completely untouched.

---

## User Review Required

> [!IMPORTANT]
> Please review the following design choices before approving implementation:
>
> 1. **Cross-Shard Workflow Mapping (`cross_shard_ratio`)**: In the 6-step supply-chain workflow (`/session/start` → `scan` → `validate` → `qc` → `label` → `commit`), when a workflow is selected as `cross_shard` (according to `cross_shard_ratio`), all 6 steps of that session target `[initiatorShard, partnerShard]` (`partnerShard = (initiatorShard + 1) % S` or randomized `!= initiatorShard`) so both involved shards maintain identical session state and ledger views (`tx_log`) without artificial `404` mismatches. Intra-shard workflows (`1 - cross_shard_ratio`) target `[initiatorShard]` only and run completely in parallel across shards.
> 2. **Client Reply Quorum (`f + 1` per Involved Shard)**: Following SharPer Sections 4.1 & 4.2, replicas run full `2f+1` `Accept` (Prepare) and `2f+1` `Commit` consensus across every involved cluster before executing, and the client collects `f_j + 1` valid matching signed `Reply` messages from **each** involved cluster $p_j \in P$ (ensuring at least one honest replica in every involved shard executed the transaction before $t_{\text{res}}$).
> 3. **Default Port Allocation**: To avoid collisions with `baselines/pbft/` (`11000/12000/13000`, gateway `8080`) and `layer-1`/`layer-2` (`5000/6000/7000`), SharPer defaults to `14000+globalID` (P2P), `15000+globalID` (Client), `16000+globalID` (HTTP metrics), and `8081` (Gateway), all configurable via flags/scripts.

---

## Exact Proposed File Tree (`baselines/sharper/`)

```text
baselines/sharper/
├── docs/
│   └── sharper_journal.pdf              # (Existing, untouched)
├── go.mod                               # Module github.com/ahmadzakiakmal/thesis-extension/baselines/sharper (go 1.24.0, go.etcd.io/bbolt v1.3.11)
├── Dockerfile                           # Multi-stage Alpine build for sharper-node, sharper-gateway, sharper-benchmark
├── Makefile                             # tidy, build, docker-build, setup, run, stop, clean, test, test-workflow, bench-*
├── README.md                            # Architecture, quick start, and benchmarking guide
├── configs/
│   └── cluster.template.json            # Sample S=2, n_i=4 (f_i=1) cluster configuration
├── cmd/
│   ├── node/
│   │   └── main.go                      # Replica daemon + /health, /status, /metrics/storage, /metrics/network
│   ├── gateway/
│   │   └── main.go                      # HTTP API gateway routing requests through SharPer intra/cross-shard consensus
│   └── benchmark/
│       └── main.go                      # Latency, cross-shard ratio & concurrency sweep runner -> CSV/JSON
├── pkg/
│   ├── app/
│   │   ├── models.go                    # Domain models + StorageStats (mirrored from baselines/pbft)
│   │   ├── store.go                     # Embedded bbolt store + GetStorageStats (logical_state_bytes, disk_bytes)
│   │   └── statemachine.go              # Deterministic 6-step supply-chain state machine (per-session package binding)
│   ├── config/
│   │   └── config.go                    # Multi-shard ClusterConfig (S shards x n_i = 3f_i+1), validation & generators
│   ├── crypto/
│   │   └── keys.go                      # Ed25519 key derivation (shard/replica & client), signing, verification, SHA-256
│   ├── protocol/
│   │   ├── messages.go                  # Intra-shard & SharPer cross-shard wire messages + signing bytes
│   │   ├── sharper.go                   # SharPer protocol engine (intra-shard PBFT + flattened cross-shard + deadlock/conflict + primary failure)
│   │   └── sharper_test.go              # Unit, cross-shard, deadlock resolution, concurrency=100, metrics & BFT fault tests
│   ├── transport/
│   │   └── tcp.go                       # Length-prefixed TCP Server & PeerMesh with intra_shard_bytes & cross_shard_bytes counters
│   └── client/
│       └── client.go                    # Multi-shard multiplexed TCP client measuring L = t_res - t_req
├── scripts/
│   ├── setup-cluster.sh                 # Generates cluster.docker.json, cluster.host.json, and docker-compose.yml
│   ├── start-local.sh                   # Starts S * n_i local replicas + gateway
│   ├── stop-local.sh                    # Stops local SharPer cluster
│   ├── run-docker.sh                    # Builds image & launches Docker Compose SharPer cluster
│   ├── test-workflow.sh                 # Smoke tests intra-shard & cross-shard 6-step workflows + metrics
│   └── run-benchmarks.sh                # Automated sweeps across S, n_i, cross_shard_ratio, and concurrency
└── results/                             # CSV, JSON, and summary JSON outputs
```

---

## Protocol Architecture & Cross-Shard Coordination Design

### 1. Flattened Committee-Sharded Topology (`pkg/config/`)
- Network is partitioned into $S \ge 2$ shards ($p_0, \dots, p_{S-1}$), each with $n_i = 3f_i + 1$ replicas (e.g., `S=2,3,4` and `n_i=4,7`).
- Each replica has a global ID `0 .. S*n_i - 1`, `ShardID`, and `LocalID`, with an independent per-shard view $v_s$ and primary $\pi(p_s) = (s \cdot n_i) + (v_s \bmod n_i)$.
- No Layer-1 global verifier and no optimistic L2 buffer; every request completes full BFT consensus across its participating cluster(s) before replying.

### 2. Dual Consensus Paths (`pkg/protocol/sharper.go`)

```mermaid
flowchart LR
    C[Client] -->|Intra-Shard: P = p_i| PI[Primary of p_i]
    PI -->|PROPOSE| RI[Replicas of p_i]
    RI <-->|2f ACCEPT & 2f+1 COMMIT| RI
    RI -->|f+1 REPLY| C

    C2[Client] -->|Cross-Shard: P = p_i, p_j| PX[Initiator Primary of p_i]
    PX -->|CrossPropose h_i, d, m| ALL[All Replicas in p_i and p_j]
    ALL <-->|2f+1 CrossAccept per shard| ALL
    ALL <-->|2f+1 CrossCommit per shard| ALL
    ALL -->|f+1 REPLY per shard| C2
```

- **Intra-Shard Path (Algorithm / Section 4.1)**:
  - Runs standard 3-phase PBFT (`PrePrepare` → `Prepare` → `Commit` → `Reply`) strictly within the owning cluster $p_i$ using `ScopeIntraShard`.
  - Different shards assign local sequence numbers independently and process intra-shard transactions in parallel.
- **Cross-Shard Path (Section 4.2, Algorithm 3)**:
  1. Initiator primary $\pi(p_i)$ assigns local sequence $h_i$ and multicasts `CrossPropose` directly to all replicas of all involved shards $P$ (`ScopeCrossShard`).
  2. Each replica $r \in p_j$ ($p_j \in P$) validates the signature, digest, and $h_i$ watermark. If $r$ is not waiting on an uncommitted overlapping cross-shard transaction $m'$ with $|P_m \cap P_{m'}| > 1$, $r$ assigns its local $h_j$ (for $j=i$, uses $h_i$) and multicasts `CrossAccept` to all replicas of all shards in $P$.
  3. When `accepted(m, h, r)` holds (`CrossPropose` + $2f_k+1$ matching `CrossAccept`s from **every** shard $p_k \in P$), $r$ multicasts `CrossCommit` with the canonical sorted sequence vector `[h_{k_1}, ..., h_{k_m}]` to all replicas of $P$.
  4. When `committed(m, h, r)` holds (`accepted` + $2f_k+1$ matching `CrossCommit`s from **every** shard $p_k \in P$), $r$ waits for lower local sequence numbers $< h_j$ in $p_j$, executes deterministically against `bbolt`, appends the `TxLogEntry` to shard $p_j$'s view of the ledger, and replies to the client.

### 3. Concurrent Ordering, Conflict Resolution & Deadlock Prevention (Section 4.3, Algorithm 4)
1. **Consistency Rule (No Overlapping Out-of-Order Commits)**:
   - Per Algorithm 3 line 9, if a replica $r \in p_j$ has an active uncommitted cross-shard transaction $m'$ and receives `CrossPropose` for $m$ where $|P_m \cap P_{m'}| > 1$, $r$ buffers $m$ instead of sending `CrossAccept` immediately.
2. **Non-Matching `CrossAccept` Resolution (`CrossSuperAccept`)**:
   - Because backups in remote shard $p_j$ ($j \neq i$) may receive concurrent intra-shard and cross-shard proposals in different TCP orders, they may propose conflicting $h_j$ values.
   - When $\pi(p_j)$ observes non-matching $h_j$ votes (either immediately when $> f_j$ conflicting votes make $2f_j+1$ impossible, or after $\tau_a$), $\pi(p_j)$ multicasts a signed `CrossSuperAccept` fixing its authoritative `h_j` to cluster $p_j$. Backups verify $< f_j$ non-matching $h_i$ (confirming $\pi(p_i)$ is honest) and adopt $\pi(p_j)$'s `h_j`, broadcasting `CrossSuperAccept` (with $\pi(p_j)$'s signature attached) to all shards in $P$.
   - Also supports `-conflict-mode=super` (heavy cross-shard optimization from Section 4.3) where $\pi(p_i)$ sends `CrossSuperPropose` initially so remote primaries assign $h_j$ deterministically upfront.
3. **Deadlock Detection & Deterministic Total-Order Resolution (Abort/Undo-Safe)**:
   - If two concurrent transactions $m$ (on $\{p_0, p_1\}$ initiated by $p_0$) and $m'$ (on $\{p_0, p_1\}$ initiated by $p_1$) arrive in opposite orders, $p_0$ accepts $m$ and buffers $m'$ while $p_1$ accepts $m'$ and buffers $m$.
   - **Deterministic Total Order**: Transactions are strictly ordered by `(InitiatorShard, InitiatorSeq, Digest)` (matching Section 4.3: sequence number if same initiator shard, initiator shard ID if different initiator shards).
   - **Safety-Preserving Undo & `NOOP` Slot Retirement**: After $\tau_a$ (if $m'$ has **not** reached `acceptedAll`), the cluster holding the lower-priority transaction $m'$ while buffering a higher-priority $m \prec m'$ triggers deadlock resolution:
     - Retires $m'$'s uncommitted local slot $h_j(m')$ in $p_j$ to `NOOP` (so local sequential execution never stalls and no second real transaction can ever reuse slot $h_j(m')$ — preserving Lemma 4.1 safety).
     - Clears $m'$'s uncommitted `CrossAccept`s in $p_j$, re-buffers $m'$ behind $m$, and issues `CrossSuperAccept` for $m$ at a fresh `nextSeq` in $p_j$.
     - Once $m$ commits on all shards in $P_m$, $m'$ unblocks and (if $p_j$ was $m'$'s initiator) is re-proposed with a fresh `h_j' = nextSeq` via `CrossSuperPropose`.
     - Anti-starvation: while resolving a deadlocked pair, primaries do not admit new conflicting cross-shard proposals ahead of the queued deadlocked set.
4. **Per-Shard Primary Failure Handling (Section 4.4)**:
   - Watchdog timer $\tau_f \gg \tau_a$ triggers per-shard `FAILURE-QUERY` / `NEW-PRIMARY` view change (and remote `ACCEPT-QUERY` / `COMMIT-QUERY` to the initiator cluster) without halting unrelated shards.

---

## Component-by-Component Changes (All Strictly Inside `baselines/sharper/`)

### `pkg/config/config.go`
- Define `ReplicaConfig` (`ID`, `ShardID`, `LocalID`, `Name`, `Host`, `P2PPort`, `ClientPort`, `HTTPPort`, `PublicKey`) and `ClusterConfig` (`ClusterName`, `NumShards`, `NodesPerShard`, `FPerShard`, `ConflictTimeoutMs` $\tau_a$, `ViewChangeTimeoutMs` $\tau_f$, `RequestTimeoutMs`, `ConflictMode`, `Replicas`).
- Validate `NumShards >= 1` (supporting `2, 3, 4, ...`) and `NodesPerShard = 3f + 1 >= 4`.
- Helper methods: `ReplicasInShard(shardID)`, `PrimaryForView(shardID, view)`, `PrepareQuorum()`, `CommitQuorum()`, `ReplyQuorum()` (`FPerShard + 1`), `DefaultClusterConfig(numShards, nodesPerShard, ...)`.

### `pkg/crypto/keys.go`
- Reuse Ed25519 + SHA-256 helpers from `baselines/pbft/pkg/crypto/keys.go` (`DeriveReplicaKeyPair(seed, globalID)`, `DeriveClientKeyPair`, `Sign`, `Verify`, `HashBytes`).

### `pkg/transport/tcp.go`
- Reuse length-prefixed framed TCP `Server` and `PeerMesh` from `baselines/pbft/pkg/transport/tcp.go`.
- Extend `Envelope` with `Scope string` (`"intra_shard"` vs `"cross_shard"`).
- Extend `Metrics` and `NetworkStats` to expose both aggregate counters (`bytes_sent`, `bytes_recv`, `messages_sent`, `messages_recv`) and scoped bandwidth counters:
  - `intra_shard_bytes` (`intra_shard_bytes_sent`, `intra_shard_bytes_recv`, `intra_shard_messages_sent`, `intra_shard_messages_recv`)
  - `cross_shard_bytes` (`cross_shard_bytes_sent`, `cross_shard_bytes_recv`, `cross_shard_messages_sent`, `cross_shard_messages_recv`)

### `pkg/app/` (`models.go`, `store.go`, `statemachine.go`)
- Reuse `models.go` and `store.go` (`bbolt` single `.db` file per replica, `GetStorageStats()` returning `logical_state_bytes` and `disk_bytes`).
- Extend `TxLogEntry` with optional `ShardID`, `TargetShards`, `SeqVector` metadata for SharPer DAG ledger auditability.
- Keep identical request payload schema (`/info`, `/session/start`, `/session/{id}/scan`, `/validate`, `/qc`, `/label`, `/commit`), default signature `"sig_acme_electronics_001"`, and per-session `SessionPackageState` binding so `concurrency=100` has zero package-level race failures.

### `pkg/protocol/` (`messages.go`, `sharper.go`, `sharper_test.go`)
- Implement intra-shard PBFT + SharPer flattened cross-shard consensus (`CrossPropose`, `CrossAccept`, `CrossSuperPropose`, `CrossSuperAccept`, `CrossCommit`, `CrossReply`, `AcceptQuery`, `CommitQuery`, `FailureQuery`, `NewPrimary`).
- Implement `Node` exposing `/status` (`NodeStatus` with `shard_id`, `local_id`, `num_shards`, `nodes_per_shard`, `f_per_shard`, `Network`, `Storage`).

### `pkg/client/client.go`
- Maintain persistent TCP mux connections to all $N = S \cdot n_i$ replicas.
- `Execute(ctx, clientID, reqID, targetShards, op)` submits to $\pi(p_{\text{target}[0]})$, collects $f_j+1$ matching signed replies from every $p_j \in \text{targetShards}$, and measures exact client latency $L = t_{\text{res}} - t_{\text{req}}$.
- `ExecuteWorkflow(...)` supports both intra-shard (`targetShards = [s]`) and cross-shard (`targetShards = [s_0, s_1]`) 6-step workflows.

### `cmd/` (`node/main.go`, `gateway/main.go`, `benchmark/main.go`)
- `cmd/node/main.go`: CLI flags/env vars (`-id`, `-shards` / `SHARPER_SHARDS`, `-nodes-per-shard` / `SHARPER_NODES_PER_SHARD`, `-config`, `-data-dir`, `-bind-all`, `-bbolt-no-sync`, `-conflict-mode`).
- `cmd/gateway/main.go`: HTTP server accepting `X-Shard-ID` (default `0`) and `X-Target-Shards` (e.g., `"0,1"`) or `X-Cross-Shard: true` headers and routing every request through full SharPer BFT consensus.
- `cmd/benchmark/main.go`: Supports `-mode=latency|concurrency|sweep|ratio-sweep`, `-shards`, `-nodes-per-shard`, `-n=100`, `-concurrency`, `-sweep`, `-cross-shard-ratio`, `-ratios="0.0,0.05,0.15,0.30"`, writing CSV + JSON + summary JSON to `baselines/sharper/results/` with exact schema:
  `baseline,num_shards,nodes_per_shard,f_per_shard,cross_shard_ratio,tx_type,concurrency,req_id,latency_ms,success,timestamp`

### Orchestration (`Dockerfile`, `Makefile`, `configs/`, `scripts/`)
- Mirror `baselines/pbft/` `Makefile`, `Dockerfile`, `configs/cluster.template.json`, and all 6 scripts (`setup-cluster.sh`, `start-local.sh`, `stop-local.sh`, `run-docker.sh`, `test-workflow.sh`, `run-benchmarks.sh`) parameterized by `-s <num_shards>` and `-n <nodes_per_shard>`.

---

## Verification Plan

### Automated Tests
1. `cd baselines/sharper && go test -v -race ./...` (or inside Docker/host Go toolchain):
   - Cluster config validation (`S=2,3,4`, `n_i=4,7`).
   - Intra-shard 6-step workflow on multiple shards in parallel + `bbolt` `logical_state_bytes` & `disk_bytes` check.
   - Cross-shard 6-step workflow (`S=2,3,4`) verifying involved shards commit & replicate identical state while uninvolved shards do **not** store the transaction in `bbolt`.
   - Concurrent conflicting cross-shard transactions & cyclic deadlock resolution (`m` from shard 0 and `m'` from shard 1 on `{0, 1}`) verifying both commit in identical total order across shards.
   - High-concurrency (`concurrency=100`) mixed intra/cross-shard stress test (`cross_shard_ratio=0.30`).
   - Transport metrics verification (`intra_shard_bytes > 0` and `cross_shard_bytes > 0`).
   - Byzantine fault tolerance tests (`FaultSilent`, `FaultCorruptReply`, `FaultEquivocate` triggering per-shard view change).
2. Build verification:
   - `make build` (builds `sharper-node`, `sharper-gateway`, `sharper-benchmark`) or `docker build`.

### Manual / Script Verification
1. `./scripts/start-local.sh -s 2 -n 4 --clean` (or `./scripts/run-docker.sh -s 2 -n 4`) followed by `./scripts/test-workflow.sh` (verifying both intra-shard and cross-shard workflows + `/metrics/storage` and `/metrics/network`).
2. `./bin/sharper-benchmark -mode=ratio-sweep -shards=2 -nodes-per-shard=4 -n=100 -ratios=0.0,0.05,0.15,0.30 -concurrency=1` and `-concurrency=100`, inspecting CSV columns in `baselines/sharper/results/`.
3. `git status` check confirming zero modifications outside `baselines/sharper/`.
