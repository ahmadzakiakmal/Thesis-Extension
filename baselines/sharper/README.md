# SharPer committee-sharded BFT baseline

This directory contains a standalone implementation of SharPer, following Amiri, Agrawal, and El Abbadi, “SharPer: Sharding Permissioned Blockchains Over Network Clusters,” SIGMOD 2021. It runs independently of the Layer-1, Layer-2, benchmark, and PBFT baseline directories.

SharPer divides replicas into committees. Each replica stores its committee's application state and ledger view. Intra-shard requests use a local PBFT path. A cross-shard request names every involved shard and completes signed accept and commit quorums in each of them before those replicas execute and reply. There is no global verifier and no optimistic execution buffer.

## Requirements

- Go 1.24 or later
- Bash, curl, and jq for local scripts
- Docker Compose for the container workflow

The default S=2, n_i=4 topology has f_i=1 and uses P2P ports 14000+, client ports 15000+, metrics ports 16000+, and gateway port 8081. The setup script can change the base ports.

## Start a local cluster

From this directory, generate the host and Docker configs and compose file with

```bash
bash ./scripts/setup-cluster.sh -s 2 -n 4
```

Build and start the local processes with

```bash
make build
bash ./scripts/start-local.sh -s 2 -n 4
```

Run the HTTP workflow smoke test and stop the cluster with

```bash
bash ./scripts/test-workflow.sh
bash ./scripts/stop-local.sh
```

The smoke test runs one six-step workflow on one shard and another across two shards. It checks a committed session, matching session reads from the two participating shards, storage metrics, and scoped network counters.

For Docker, use `bash ./scripts/run-docker.sh -s 2 -n 4`. `docker compose down` stops containers while retaining their volumes. `make clean` removes generated binaries, local data, and generated configuration files.

## HTTP API

Requests are routed through the gateway and ordered by consensus. `X-Shard-ID` selects the initiating shard and defaults to shard 0. Use `X-Target-Shards` with a comma-separated target set or set `X-Cross-Shard: true` to select the initiating shard and its next shard. For example

```bash
curl -X POST http://127.0.0.1:8081/session/start \
  -H 'Content-Type: application/json' \
  -H 'X-Shard-ID: 1' \
  -H 'X-Cross-Shard: true' \
  -d '{"operator_id":"OPR-001"}'
```

The application surface is `/info`, `/session/start`, `/session/{id}/scan`, `/validate`, `/qc`, `/label`, `/commit`, and `GET /session/{id}`. Cross-shard workflows keep all six operations on the same initiating and partner shards so session reads see identical state. Intra-shard workflows name one shard and run independently across committees.

Replica endpoints include `/health`, `/status`, `/metrics/storage`, and `/metrics/network`. Network metrics report aggregate counters and separate intra-shard and cross-shard sent and received bytes and messages. Storage metrics report logical state bytes, physical database bytes, and entity counts.

## Topology and protocol settings

Each shard must have `n_i=3f_i+1` replicas. Replica IDs are flattened across shards, with `shard_id=id/n_i` and `local_id=id%n_i`. Each shard maintains its own view and primary rotation. `conflict_mode` accepts `standard` and `super`. The protocol orders overlapping cross-shard proposals by initiator shard, initiator sequence, and digest. When an uncommitted lower-priority slot must be retired, the cluster records a `NOOP` at that slot and reproposes the request after the higher-priority transaction commits.

The default replica and client keys are deterministically derived for repeatable baseline runs. Replace this development key derivation with a managed identity scheme before any deployment outside a controlled benchmark environment.

## Build, tests, and benchmark sweeps

```bash
make test
make bench-latency SHARDS=2 NODES_PER_SHARD=4 ITERATIONS=100
make bench-ratio SHARDS=2 NODES_PER_SHARD=4 ITERATIONS=100 CONCURRENCY=100
```

The Go tests cover topology validation, intra- and cross-shard workflows, cross-shard state replication, overlap ordering, concurrency, scoped bandwidth metrics, and fault behavior. `scripts/run-benchmarks.sh` automates shard count, committee size, cross-shard ratio, and concurrency sweeps. Results are written under `results/` as CSV, per-request JSON, and summary JSON. The CSV columns are `baseline,num_shards,nodes_per_shard,f_per_shard,cross_shard_ratio,tx_type,concurrency,req_id,latency_ms,success,timestamp`.

Example ratio sweep

```bash
./bin/sharper-benchmark -mode=ratio-sweep -shards=2 -nodes-per-shard=4 \
  -n=100 -ratios=0.0,0.05,0.15,0.30 -concurrency=100 \
  -config=./configs/cluster.host.json -out-dir=./results
```
