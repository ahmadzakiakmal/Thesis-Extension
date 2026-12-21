# End-to-end committed throughput and latency

This directory contains the shared workload, Docker runner, resource-limit overlays, and result files for PBFT, SharPer, and the proposed L2/L1 system. Run all benchmark commands from this directory on the Ubuntu Docker host.

## Protocol boundary

The benchmark client uses HTTP JSON for all three methods. PBFT and SharPer use their existing HTTP gateways, while the proposed system uses its L2 HTTP service. The internal replication protocols remain different. PBFT and SharPer use their own replica transports, and the proposed system uses CometBFT for L1 consensus. The comparison therefore standardizes the client-facing protocol and workload, rather than the internal consensus protocol.

## Measurement boundaries

Each workflow sends the same six sequential requests with the same default fixture values.

1. `POST /session/start`
2. `POST /session/{id}/scan`
3. `POST /session/{id}/validate`
4. `POST /session/{id}/qc`
5. `POST /session/{id}/label`
6. `POST /session/{id}/commit`

For PBFT and SharPer, end-to-end latency begins immediately before the `start` HTTP request and ends after the successful `commit` response has been read. Each response follows consensus execution and a synchronous bbolt state write. The native client waits for a matching reply quorum, so every counted response has been persisted by the replicas in that reply quorum. This does not establish that every replica has persisted the request at the instant the gateway replies. The nodes leave bbolt fsync enabled by default.

For the proposed method, the benchmark records three values.

- **L2 execution latency** starts before `start` and ends after the successful `label` response.
- **L1 settlement latency** covers the final `commit` request through the L2 response after it has received L1 confirmation and marked the L2 session committed.
- **Initial-request-to-final-consensus latency** starts before `start` and ends after that successful settled `commit` response. This is the L1-settled end-to-end value and the whole workflow metric, so it is counted once.

Committed throughput is successful full workflows divided by total run wall time. Failures remain in the records and affect success rate and elapsed time. Failed workflows do not contribute to the committed count or latency percentiles. The health or info preflight is excluded from the measurements. There is no unmeasured workflow warm-up.

## Docker run from this directory

On Ubuntu, change into this directory once.

```sh
cd /path/to/Thesis-Extension/benchmark/end-to-end
```

For the run record, capture the same host’s CPU, memory, OS, and Docker versions once. For example, use `lscpu`, `free -h`, `lsb_release -a`, and `docker version`.

Use the same CPU limit, memory limit, workload count, and concurrency for each run. This example gives every runtime container, including the benchmark client, 1 CPU and 1 GiB of memory.

```sh
bash ./run.sh pbft --cpus 1.0 --memory 1g --n 100 --concurrency 1
bash ./run.sh sharper --cpus 1.0 --memory 1g --n 100 --concurrency 1 --shard-id 0
bash ./run.sh proposed --l1-nodes 4 --l2-nodes 6 --cpus 1.0 --memory 1g --n 100 --concurrency 1
```

For the proposed method, `--l1-nodes` and `--l2-nodes` configure the actual generated topology. L1 must have at least four validators. L2 supports one through sixteen shards. The benchmark assigns workflows round-robin across the configured L2 shards, and each workflow stays on its selected shard from start through commit.

The runner builds the selected method’s Docker images, generates the proposed L1 and L2 Compose files in the ignored `runtime/` directory, applies the same per-container resource limits to every generated node and PostgreSQL service, waits for all configured HTTP endpoints, runs the benchmark in a Docker container, saves results, and stops the temporary stack. Each method runs sequentially, so the stacks do not compete for host CPU, memory, or ports. Output and container logs are saved under `records/`.

Keep the host ports mapped by the selected Compose file free before a run. For the example 4+6 topology, the main HTTP ports are PBFT `8080`, SharPer `8081`, proposed L2 `7000` through `7005`, and proposed L1 `5000` through `5003`.

The Compose files use `cpus` and `mem_limit`, which apply the equivalent Docker CPU quota and memory limit to every service container. The benchmark container receives explicit `docker run --cpus` and `--memory` flags. `--cpus` and `--memory` accept Docker-compatible values such as `1.5` and `2g`.

The proposed-method run generates its CometBFT configuration in this directory’s ignored `runtime/` subdirectory. It requires the CometBFT CLI version used by this repository (`v1.0.1`), `jq`, `sed`, `curl`, Docker, and Docker Compose v2 on the Ubuntu host. It does not use or overwrite `layer-1/node-config`.

Optional workload flags include `--pkg`, `--sig`, and `--timeout`. SharPer accepts `--shard-id`. Use the same values in each run when changing the defaults.

## Results

The runner writes one workflow CSV, one step CSV, a summary JSON, and a container log file per method run. The workflow CSV contains full-workflow latency and, for the proposed system, the selected L2 shard and the L2 and L1 phase times. The step CSV contains HTTP status and request latency for each request. The summary JSON reports committed workflows per second, success rate, and latency percentiles.

## Configuration comparability

PBFT starts 10 replicas and SharPer starts 3 shards with 4 replicas per shard. The proposed topology is selected per run. For a 4+6 test, it starts 4 L1 validators and 6 L2 shards with their PostgreSQL containers. The runner applies the same CPU and memory cap to each container and runs only one method at a time. Report the selected node counts with the results.
