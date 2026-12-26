# End-to-end committed throughput and latency

This directory contains the shared workload, Docker runner, resource-limit overlays, and result files for PBFT, SharPer, and the proposed L2/L1 system. Run all benchmark commands from this directory on the Ubuntu Docker host.

## Protocol boundary

The benchmark client uses HTTP JSON for all three methods. PBFT and SharPer use their existing HTTP gateways, while the proposed system uses its L2 HTTP service. The internal replication protocols remain different. PBFT and SharPer use their own replica transports, and the proposed system uses CometBFT for L1 consensus. The comparison therefore standardizes the client-facing protocol and workload, rather than the internal consensus protocol.

## Measurement boundaries

Each workflow sends the same six sequential requests using the default test fixtures.

1. `POST /session/start`
2. `POST /session/{id}/scan`
3. `POST /session/{id}/validate`
4. `POST /session/{id}/qc`
5. `POST /session/{id}/label`
6. `POST /session/{id}/commit`

For PBFT and SharPer, end-to-end latency begins immediately before the `start` HTTP request and ends after the successful `commit` response has been read. Each response follows consensus execution and a synchronous bbolt state write. For PBFT, the gateway first requires a safe matching reply quorum, then waits until every configured replica reports that its bbolt `last_exec_seq` has reached that request's sequence. This makes the completion point include every replica's durable application write without depending on delivery of every client-reply socket. The nodes leave bbolt fsync enabled by default.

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

The suite runs 100 workflows at concurrency 100 for each configuration. The default is 1 CPU and 1 GiB of memory per container, including the benchmark client.

| Scenario | SharPer | PBFT | Proposed |
| --- | --- | --- | --- |
| 8-node | 2 clusters × 4 replicas | 8 replicas, f = 2 | 4 L1 + 4 L2 |
| 12-node | 3 clusters × 4 replicas | 12 replicas, f = 3 | 4 L1 + 8 L2 |
| 16-node | 4 clusters × 4 replicas | 16 replicas, f = 5 | 4 L1 + 12 L2 |
| 20-node | 5 clusters × 4 replicas | 20 replicas, f = 6 | 4 L1 + 16 L2 |
| 24-node | 6 clusters × 4 replicas | 24 replicas, f = 7 | 4 L1 + 20 L2 |
| 28-node | 7 clusters × 4 replicas | 28 replicas, f = 9 | 4 L1 + 24 L2 |
| 36-node | 9 clusters × 4 replicas | 36 replicas, f = 11 | 4 L1 + 32 L2 |
| 40-node | 10 clusters × 4 replicas | 40 replicas, f = 13 | 4 L1 + 36 L2 |
| 48-node | 12 clusters × 4 replicas | 48 replicas, f = 15 | 4 L1 + 44 L2 |
| 56-node | 14 clusters × 4 replicas | 56 replicas, f = 18 | 4 L1 + 52 L2 |

### Run all ten scenarios for one method

Use `--method` to run all ten node-count scenarios for only PBFT, SharPer, or
the proposed method. For example, to run only PBFT:

```sh
bash ./run-all.sh --method pbft --cpus 1.0 --memory 1g
```

The method values are `pbft`, `sharper`, and `proposed`. Each selected method
runs once for every scenario and saves results under
`records/scenario-<total_nodes>/`. The same option works with
`run-scenario.sh` when you want one node-count scenario only, such as
`bash ./run-scenario.sh 20 --method sharper`.

### Run all methods across all ten scenarios

```sh
bash ./run-all.sh --cpus 1.0 --memory 1g
```

The default `--method all` behavior runs SharPer, PBFT, and the proposed method sequentially for each of the ten scenarios in ascending node-count order. Each method tears down its Docker stack before the next one starts. The flags apply the same limits to all thirty runs and can be omitted to use the defaults.

Results from every run are written directly into the directory for that scenario.

```text
records/
  scenario-8/
  scenario-12/
  scenario-16/
  scenario-20/
  scenario-24/
  scenario-28/
  scenario-36/
  scenario-40/
  scenario-48/
  scenario-56/
```

Each scenario directory holds the workflow CSVs, step CSVs, summary JSONs, and container logs for the methods you selected. A runner error stops the selected scenario and the all-scenarios command, preserving results already saved. Individual workflow failures are recorded in the summaries and the benchmark run continues.

### Run one scenario by itself

Pass the total node count to run all methods for only that scenario, or pass `--method` to restrict it to one method.

```sh
bash ./run-scenario.sh 8 --cpus 1.0 --memory 1g
```

Choose `8`, `12`, `16`, `20`, `24`, `28`, `36`, `40`, `48`, or `56`. For example, run only the 56-node scenario with

```sh
bash ./run-scenario.sh 56 --cpus 1.0 --memory 1g
```

PBFT sets `f = floor((n-1)/3)` and uses the smallest safe quorum `q = floor((n+f)/2)+1`. The prepare threshold counts the primary’s pre-prepare plus `q-1` prepare messages. The end-to-end benchmark then waits for a persisted reply from all `n` replicas. This preserves quorum intersection when the requested node count is above the minimum `3f+1` size. For SharPer, `--shard-id all` uses round-robin routing across all configured shards. Proposed runs also use round-robin routing across the L2 shards. L2 identifiers continue from `a` through `z`, then `aa` through `az`. Each workflow stays on its selected shard from start through commit.

The PBFT end-to-end gateway waits for a matching reply quorum and then checks every replica's bbolt sequence, while the gateway starts only after all configured client reply routes are registered. Its gateway allows ten minutes for each request by default, and the benchmark client allows eleven minutes. PBFT's default view-change timeout is five minutes. The client retries the primary every five seconds. The primary also resends an active pre-prepare when it receives a duplicate request and fewer than all replicas have committed it. Replicas retransmit their active prepare and commit messages, and a reply-recovery request can prompt a replica to resend a cached reply. Startup checks all replicas' peer links concurrently, allows 15 minutes by default, and scales the gateway reply-route wait with PBFT node count. Timeout values can be changed with `--pbft-mesh-timeout-seconds`, `--pbft-request-timeout-ms`, `--pbft-view-change-timeout-ms`, and `--timeout`.

The runner builds the selected method’s Docker images and generates that run’s cluster configuration and Compose files in `runtime/`. It sets the same CPU and memory caps on the nodes, gateways, PostgreSQL services, and benchmark client. Run individual configurations one at a time on the same host. The runner removes the temporary stack and saves output and container logs under `records/` by default. Use `./run.sh … --out-dir PATH` to choose a results directory for an individual run.

PBFT replicas, gateway, and benchmark client communicate inside that run's private Docker network, so PBFT does not publish node or gateway ports on the host. SharPer uses host port `8081`. Proposed runs map L1 ports `5000` through `5003` and L2 ports `7000` through `7051` for the 56-node scenario by default. If any proposed HTTP host ports are already in use, set `--l1-http-port-base` or `--l2-http-port-base` to a free range. For example, `bash ./run-all.sh --method proposed --l1-http-port-base 5010 --l2-http-port-base 7010` runs the proposed method across all scenarios using L1 ports `5010` through `5013` and L2 ports beginning at `7010`. The service ports inside the Docker network remain unchanged. The same flags are available in `run-scenario.sh` and `run.sh`.

At 56 nodes, the proposed topology contains 4 L1 validators, 4 L1 PostgreSQL services, 52 L2 services, and 52 L2 PostgreSQL services. The benchmark client brings the total to 113 containers. A `1g` memory cap applies to each container and does not reserve 1 GiB from the host. The aggregate caps could reach 113 GiB if every container used its full limit. Actual feasibility depends on host memory and Docker overhead, so the largest workload needs a host with enough available RAM. The `1.0` CPU cap is also per container, and all containers share the host’s CPU capacity.

The Compose files use `cpus` and `mem_limit`, which apply the equivalent Docker CPU quota and memory limit to every service container. The benchmark container receives explicit `docker run --cpus` and `--memory` flags. `--cpus` and `--memory` accept Docker-compatible values such as `1.5` and `2g`.

The proposed-method run generates its CometBFT configuration in this directory’s ignored `runtime/` subdirectory. It requires the CometBFT CLI version used by this repository (`v1.0.1`), `jq`, `sed`, `curl`, Docker, and Docker Compose v2 on the Ubuntu host. It does not use or overwrite `layer-1/node-config`.

For proposed runs, each L2 shard seeds one independent package per requested workflow. The benchmark selects a distinct package ID for each workflow, so concurrent workflows do not overwrite a shared package-to-session association. The runner also sets CometBFT’s `max_subscriptions_per_client` on each generated L1 node to at least the effective benchmark concurrency, avoiding the default limit of five active commit subscriptions. The selected `--timeout` is applied to the L2-to-L1 HTTP client as well as the benchmark client.

Optional workload flags include `--pkg`, `--sig`, and `--timeout`. For the proposed method, `--pkg` is the base package ID and a workflow suffix is added automatically. Use the same values in each run when changing the defaults.

## Results

The runner writes one workflow CSV, one step CSV, a summary JSON, and a container log file per method run. The workflow CSV records the shard used by each SharPer or proposed workflow. The proposed CSV also records the L2 and L1 phase times. The step CSV contains HTTP status and request latency for each request. The summary JSON reports committed workflows per second, success rate, and latency percentiles.

## Configuration comparability

Use `total_nodes` in the summary JSON to compare service node counts across methods. It counts the replicas for PBFT and SharPer and adds the L1 validators and L2 services for the proposed method. For proposed runs, `n_nodes` is the L1 count and `num_shards` is the L2 count. The filenames include both counts, for example `e2e_proposed_n4_l2n8_c100_…`. Gateways, databases, and the benchmark client are supporting containers outside the scenario’s node count.
