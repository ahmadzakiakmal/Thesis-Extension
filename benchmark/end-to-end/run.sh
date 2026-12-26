#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
CURRENT_DIR="$(pwd -P)"
if [[ "$CURRENT_DIR" != "$SCRIPT_DIR" ]]; then
  echo "Run the benchmark from $SCRIPT_DIR" >&2
  exit 2
fi
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

usage() {
  cat <<'EOF'
Usage
  ./run.sh <pbft|sharper|proposed> [options]

Options
  --cpus VALUE        CPU limit per container (default 1.0)
  --memory VALUE      Memory limit per container (default 1g)
  --n VALUE           Number of workflows (default 100)
  --concurrency VALUE Concurrent workflows (default 1)
  --pbft-nodes VALUE  PBFT replica count (minimum 4, default 10)
  --pbft-view-change-timeout-ms VALUE  PBFT view-change timeout (default 300000)
  --pbft-request-timeout-ms VALUE      PBFT consensus timeout per request (default 600000)
  --pbft-mesh-timeout-seconds VALUE    PBFT peer startup timeout (default 900)
  --sharper-shards N  SharPer cluster count with four replicas each (default 3)
  --l1-nodes VALUE    Proposed-method L1 validator count (default 4, minimum 4)
  --l2-nodes VALUE    Proposed-method L2 shard count (default 2, range 1-52)
  --l1-http-port-base VALUE  Proposed L1 host HTTP port base (default 5000)
  --l2-http-port-base VALUE  Proposed L2 host HTTP port base (default 7000)
  --shard-id VALUE    SharPer shard ID or 'all' for round-robin routing (default 0)
  --pkg VALUE         Package ID or proposed-method base ID (default PKG-001)
  --sig VALUE         Package signature
  --timeout VALUE     HTTP timeout such as 11m (default 11m)
  --out-dir PATH      Directory for CSVs, summary JSON, and container logs (default ./records)
EOF
}

if [[ $# -lt 1 ]]; then
  usage >&2
  exit 2
fi

METHOD="$1"
shift
case "$METHOD" in
  pbft|sharper|proposed) ;;
  -h|--help) usage; exit 0 ;;
  *) echo "Unknown method '$METHOD'" >&2; usage >&2; exit 2 ;;
esac

CPUS="1.0"
MEMORY="1g"
WORKFLOWS="100"
CONCURRENCY="1"
PBFT_NODES="10"
PBFT_VIEW_CHANGE_TIMEOUT_MS="300000"
PBFT_REQUEST_TIMEOUT_MS="600000"
PBFT_MESH_TIMEOUT_SECONDS="900"
SHARPER_SHARDS="3"
SHARPER_NODES_PER_SHARD="4"
L1_NODES="4"
L2_NODES="2"
L1_HTTP_PORT_BASE="5000"
L2_HTTP_PORT_BASE="7000"
SHARD_ID="0"
PACKAGE_ID="PKG-001"
SIGNATURE="sig_acme_electronics_001"
TIMEOUT="11m"
OUT_DIR="$SCRIPT_DIR/records"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --cpus) CPUS="$2"; shift 2 ;;
    --memory) MEMORY="$2"; shift 2 ;;
    --n) WORKFLOWS="$2"; shift 2 ;;
    --concurrency) CONCURRENCY="$2"; shift 2 ;;
    --pbft-nodes) PBFT_NODES="$2"; shift 2 ;;
    --pbft-view-change-timeout-ms) PBFT_VIEW_CHANGE_TIMEOUT_MS="$2"; shift 2 ;;
    --pbft-request-timeout-ms) PBFT_REQUEST_TIMEOUT_MS="$2"; shift 2 ;;
    --pbft-mesh-timeout-seconds) PBFT_MESH_TIMEOUT_SECONDS="$2"; shift 2 ;;
    --sharper-shards) SHARPER_SHARDS="$2"; shift 2 ;;
    --l1-nodes) L1_NODES="$2"; shift 2 ;;
    --l2-nodes) L2_NODES="$2"; shift 2 ;;
    --l1-http-port-base) L1_HTTP_PORT_BASE="$2"; shift 2 ;;
    --l2-http-port-base) L2_HTTP_PORT_BASE="$2"; shift 2 ;;
    --shard-id) SHARD_ID="$2"; shift 2 ;;
    --pkg) PACKAGE_ID="$2"; shift 2 ;;
    --sig) SIGNATURE="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    --out-dir) OUT_DIR="${2:?--out-dir requires a path}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option '$1'" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ ! "$WORKFLOWS" =~ ^[1-9][0-9]*$ || ! "$CONCURRENCY" =~ ^[1-9][0-9]*$ ]]; then
  echo "--n and --concurrency must be positive integers" >&2
  exit 2
fi
if [[ "$METHOD" == "pbft" && ! "$PBFT_NODES" =~ ^[1-9][0-9]*$ ]]; then
  echo "--pbft-nodes must be a positive integer" >&2
  exit 2
fi
if [[ "$METHOD" == "pbft" && ( ! "$PBFT_VIEW_CHANGE_TIMEOUT_MS" =~ ^[1-9][0-9]*$ || ! "$PBFT_REQUEST_TIMEOUT_MS" =~ ^[1-9][0-9]*$ || ! "$PBFT_MESH_TIMEOUT_SECONDS" =~ ^[1-9][0-9]*$ ) ]]; then
  echo "PBFT timeout values must be positive integers. Peer-mesh timeout is in seconds and the others are in milliseconds" >&2
  exit 2
fi
if [[ "$METHOD" == "sharper" ]]; then
  if [[ ! "$SHARPER_SHARDS" =~ ^[1-9][0-9]*$ ]]; then
    echo "--sharper-shards must be a positive integer" >&2
    exit 2
  fi
  if [[ "$SHARD_ID" == "all" ]]; then
    SHARD_ID="-1"
  elif [[ ! "$SHARD_ID" =~ ^(0|[1-9][0-9]*)$ || "$SHARD_ID" -ge "$SHARPER_SHARDS" ]]; then
    echo "--shard-id must be 'all' or a shard ID from 0 through $((SHARPER_SHARDS - 1))" >&2
    exit 2
  fi
fi
if [[ ! "$L1_NODES" =~ ^[1-9][0-9]*$ || "$L1_NODES" -lt 4 ]]; then
  echo "--l1-nodes must be an integer of at least 4" >&2
  exit 2
fi
if [[ ! "$L2_NODES" =~ ^[1-9][0-9]*$ || "$L2_NODES" -gt 52 ]]; then
  echo "--l2-nodes must be an integer from 1 through 52" >&2
  exit 2
fi
if [[ "$METHOD" == "proposed" ]]; then
  if [[ ! "$L1_HTTP_PORT_BASE" =~ ^[1-9][0-9]{0,4}$ ]]; then
    echo "--l1-http-port-base must be a positive integer" >&2
    exit 2
  fi
  if (( L1_HTTP_PORT_BASE > 65535 || L1_HTTP_PORT_BASE + L1_NODES - 1 > 65535 )); then
    echo "--l1-http-port-base and its L1 port range must fit in 1 through 65535" >&2
    exit 2
  fi
  if [[ ! "$L2_HTTP_PORT_BASE" =~ ^[1-9][0-9]{0,4}$ ]]; then
    echo "--l2-http-port-base must be a positive integer" >&2
    exit 2
  fi
  if (( L2_HTTP_PORT_BASE > 65535 || L2_HTTP_PORT_BASE + L2_NODES - 1 > 65535 )); then
    echo "--l2-http-port-base and its L2 port range must fit in 1 through 65535" >&2
    exit 2
  fi
fi
if [[ -z "$CPUS" || -z "$MEMORY" ]]; then
  echo "--cpus and --memory must be non-empty" >&2
  exit 2
fi
if [[ -z "$PACKAGE_ID" || -z "$SIGNATURE" ]]; then
  echo "--pkg and --sig must be non-empty" >&2
  exit 2
fi
if [[ "$METHOD" == "proposed" ]]; then
  WORKFLOW_ID_DIGITS=${#WORKFLOWS}
  if [[ "$WORKFLOW_ID_DIGITS" -lt 6 ]]; then
    WORKFLOW_ID_DIGITS=6
  fi
  MAX_PACKAGE_PREFIX_LENGTH=$((50 - 2 - WORKFLOW_ID_DIGITS))
  if [[ ${#PACKAGE_ID} -gt "$MAX_PACKAGE_PREFIX_LENGTH" ]]; then
    echo "--pkg must be at most $MAX_PACKAGE_PREFIX_LENGTH characters for proposed per-workflow package IDs" >&2
    exit 2
  fi
  if [[ ${#WORKFLOWS} -gt 7 ]] || [[ "$WORKFLOWS" -gt 1000000 ]]; then
    echo "--n cannot exceed 1000000 for proposed package seeding" >&2
    exit 2
  fi
fi

command -v docker >/dev/null 2>&1 || { echo "Docker is required" >&2; exit 1; }
docker compose version >/dev/null 2>&1 || { echo "Docker Compose v2 is required" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "curl is required on the Ubuntu host" >&2; exit 1; }

mkdir -p -- "$OUT_DIR" "$SCRIPT_DIR/runtime"
OUT_DIR="$(cd -- "$OUT_DIR" && pwd -P)"
docker build -f "$SCRIPT_DIR/Dockerfile" -t thesis-e2e-benchmark:local "$SCRIPT_DIR"

RUN_TAG="$(date -u +%Y%m%d%H%M%S)-$$"
PROJECT="e2e-${METHOD}-${RUN_TAG}"
E2E_CPUS="$CPUS"
E2E_MEMORY="$MEMORY"
export E2E_CPUS E2E_MEMORY

ENDPOINT=""
BENCHMARK_NODES="0"
BENCHMARK_SHARDS="0"
BASELINE_STARTED="false"
BENCHMARK_STARTED="false"
PROPOSED_L1_STARTED="false"
PROPOSED_L2_STARTED="false"
L1_PROJECT="${PROJECT}-l1"
L2_PROJECT="${PROJECT}-l2"
RUNTIME_DIR="$SCRIPT_DIR/runtime/$RUN_TAG"
RUNTIME_L1="$RUNTIME_DIR/l1"
RUNTIME_L2="$RUNTIME_DIR/l2"
L1_LIMITS="$RUNTIME_L1/compose-limits.yml"
L2_LIMITS="$RUNTIME_L2/compose-limits.yml"
LOG_PATH="$OUT_DIR/${RUN_TAG}_${METHOD}_containers.log"
PBFT_MESH_FAILURE_REPORT=""

cleanup() {
  local exit_code=$?
  local teardown_failed=false
  set +e
  if [[ "$BASELINE_STARTED" == "true" ]]; then
    "${BASELINE_COMPOSE[@]}" logs --no-color > "$LOG_PATH" 2>&1
    if [[ "$METHOD" == "pbft" && -n "$PBFT_MESH_FAILURE_REPORT" ]]; then
      {
        printf '\nPBFT peer mesh readiness failed after %s seconds\n' "$PBFT_MESH_TIMEOUT_SECONDS"
        printf 'Last readiness report: %s\n' "$PBFT_MESH_FAILURE_REPORT"
      } >> "$LOG_PATH"
    fi
    if [[ "$METHOD" == "pbft" && "$BENCHMARK_STARTED" == "true" ]]; then
      {
        printf '\nPBFT final replica status snapshots\n'
        for ((node_id = 0; node_id < PBFT_NODES; node_id++)); do
          printf 'pbft-node%s status=' "$node_id"
          "${BASELINE_COMPOSE[@]}" exec -T "pbft-node${node_id}" \
            curl --max-time 3 -fsS "http://localhost:$((13000 + node_id))/status" || \
            printf '{"error":"status unavailable"}'
          printf '\n'
        done
      } >> "$LOG_PATH" 2>&1
    fi
    "${BASELINE_COMPOSE[@]}" down --volumes --remove-orphans || teardown_failed=true
  elif [[ "$METHOD" == "proposed" ]]; then
    if [[ "$PROPOSED_L2_STARTED" == "true" ]]; then
      docker compose --project-directory "$REPO_ROOT/layer-2" -p "$L2_PROJECT" -f "$RUNTIME_L2/docker-compose.yml" -f "$L2_LIMITS" logs --no-color > "$LOG_PATH" 2>&1
      docker compose --project-directory "$REPO_ROOT/layer-2" -p "$L2_PROJECT" -f "$RUNTIME_L2/docker-compose.yml" -f "$L2_LIMITS" down --volumes --remove-orphans || teardown_failed=true
    fi
    if [[ "$PROPOSED_L1_STARTED" == "true" ]]; then
      docker compose -p "$L1_PROJECT" -f "$RUNTIME_L1/docker-compose.yml" -f "$L1_LIMITS" logs --no-color >> "$LOG_PATH" 2>&1
      docker compose -p "$L1_PROJECT" -f "$RUNTIME_L1/docker-compose.yml" -f "$L1_LIMITS" down --volumes --remove-orphans || teardown_failed=true
    fi
  fi
  if [[ "$teardown_failed" == "true" ]]; then
    echo "Docker teardown failed for $METHOD. Compose files are in $RUNTIME_DIR" >&2
    if [[ "$exit_code" -eq 0 ]]; then
      exit_code=1
    fi
  else
    case "$RUNTIME_DIR" in
      "$SCRIPT_DIR"/runtime/*) rm -rf -- "$RUNTIME_DIR" ;;
      *) echo "Refusing to remove unexpected runtime path $RUNTIME_DIR" >&2 ;;
    esac
  fi
  if [[ "$exit_code" -ne 0 && -f "$LOG_PATH" ]]; then
    echo "Container logs saved to $LOG_PATH" >&2
  fi
  exit "$exit_code"
}
trap cleanup EXIT

wait_for_url() {
  local url="$1"
  local tries="${2:-90}"
  for ((attempt = 1; attempt <= tries; attempt++)); do
    if curl -fsS "$url" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  echo "Timed out waiting for $url" >&2
  return 1
}

wait_for_pbft_gateway() {
  local wait_seconds=$((PBFT_NODES * 10))
  local tries
  if (( wait_seconds < 180 )); then
    wait_seconds=180
  fi
  tries=$(((wait_seconds + 1) / 2))
  for ((attempt = 1; attempt <= tries; attempt++)); do
    if "${BASELINE_COMPOSE[@]}" exec -T pbft-gateway \
      curl --max-time 3 -fsS "http://127.0.0.1:8080/health" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  echo "Timed out after ${wait_seconds}s waiting for the PBFT gateway inside its Docker network" >&2
  "${BASELINE_COMPOSE[@]}" logs --tail 30 pbft-gateway >&2 || true
  return 1
}

wait_for_pbft_peer_mesh() {
  local deadline=$((SECONDS + PBFT_MESH_TIMEOUT_SECONDS))
  local expected_links=$((PBFT_NODES - 1))
  local status_report last_report=$SECONDS
  local node_id ip_output
  local -a node_containers=() node_ips=()

  for ((node_id = 0; node_id < PBFT_NODES; node_id++)); do
    node_containers+=("${PROJECT}-pbft-node${node_id}")
  done

  while (( SECONDS < deadline )); do
    ip_output="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${node_containers[@]}" 2>/dev/null)" || ip_output=""
    node_ips=()
    if [[ -n "$ip_output" ]]; then
      mapfile -t node_ips <<< "$ip_output"
    fi

    if [[ "${#node_ips[@]}" -eq "$PBFT_NODES" ]]; then
      status_report="$("${BASELINE_COMPOSE[@]}" exec -T pbft-node0 bash -c '
      node_count="$1"
      expected_links="$2"
      shift 2
      peer_ips=("$@")
      probe_dir="$(mktemp -d)"
      probe_pids=()

      probe_node() {
        local node_id="$1" host="$2" status connected total
        status="$(curl --connect-timeout 1 --max-time 4 -fsS "http://${host}:$((13000 + node_id))/status" 2>/dev/null)" || {
          printf "node%s status unavailable" "$node_id" > "$probe_dir/$node_id"
          return 0
        }
        connected="$(printf "%s" "$status" | jq -r ".peer_links_connected // empty")"
        total="$(printf "%s" "$status" | jq -r ".peer_links_total // empty")"
        if [[ ! "$connected" =~ ^[0-9]+$ || ! "$total" =~ ^[0-9]+$ || "$connected" -lt "$expected_links" || "$total" -ne "$expected_links" ]]; then
          printf "node%s links %s/%s" "$node_id" "$connected" "$total" > "$probe_dir/$node_id"
          return 0
        fi
        printf "ready" > "$probe_dir/$node_id"
      }

      for ((node_id = 0; node_id < node_count; node_id++)); do
        host="${peer_ips[$node_id]}"
        if [[ "$node_id" -eq 0 ]]; then
          host="localhost"
        fi
        probe_node "$node_id" "$host" &
        probe_pids+=("$!")
        if (( ${#probe_pids[@]} >= 8 )); then
          wait "${probe_pids[0]}" || true
          probe_pids=("${probe_pids[@]:1}")
        fi
      done

      for probe_pid in "${probe_pids[@]}"; do
        wait "$probe_pid" || true
      done
      status_report=""
      for ((node_id = 0; node_id < node_count; node_id++)); do
        result="$(cat "$probe_dir/$node_id" 2>/dev/null || printf "node%s probe failed" "$node_id")"
        if [[ "$result" != "ready" ]]; then
          if [[ -n "$status_report" ]]; then
            status_report+=", "
          fi
          status_report+="$result"
        fi
      done
      rm -rf "$probe_dir"
      if [[ -n "$status_report" ]]; then
        printf "%s" "$status_report"
        exit 1
      fi
      printf "ready"
      ' -- "$PBFT_NODES" "$expected_links" "${node_ips[@]}" 2>/dev/null)" || true
    else
      status_report="container IPs unavailable"
    fi

    if [[ "$status_report" == "ready" ]]; then
      echo "PBFT peer mesh ready: all $PBFT_NODES replicas have $expected_links/$expected_links outbound links"
      return 0
    fi
    if (( SECONDS - last_report >= 15 )); then
      echo "Waiting for PBFT peer mesh: ${status_report:-status check unavailable}"
      last_report=$SECONDS
    fi
    sleep 2
  done

  PBFT_MESH_FAILURE_REPORT="${status_report:-unavailable}"
  echo "Timed out after ${PBFT_MESH_TIMEOUT_SECONDS}s waiting for PBFT peer links to connect. Last check: ${PBFT_MESH_FAILURE_REPORT}" >&2
  return 1
}

BENCHMARK_DOCKER_NETWORK="host"
case "$METHOD" in
  pbft|sharper)
    BASELINE_DIR="$REPO_ROOT/baselines/$METHOD"
    if [[ "$METHOD" == "pbft" ]]; then
      bash "$BASELINE_DIR/scripts/setup-cluster.sh" --nodes "$PBFT_NODES" \
        --output-dir "$RUNTIME_DIR" \
        --view-change-timeout-ms "$PBFT_VIEW_CHANGE_TIMEOUT_MS" \
        --request-timeout-ms "$PBFT_REQUEST_TIMEOUT_MS" \
        --wait-for-all-replies \
        --internal-network-only
      BENCHMARK_NODES="$PBFT_NODES"
      BENCHMARK_DOCKER_NETWORK="${PROJECT}_pbft-network"
      ENDPOINT="http://pbft-gateway:8080"
    else
      bash "$BASELINE_DIR/scripts/setup-cluster.sh" --shards "$SHARPER_SHARDS" \
        --nodes-per-shard "$SHARPER_NODES_PER_SHARD" --output-dir "$RUNTIME_DIR"
      BENCHMARK_NODES=$((SHARPER_SHARDS * SHARPER_NODES_PER_SHARD))
      BENCHMARK_SHARDS="$SHARPER_SHARDS"
      ENDPOINT="http://127.0.0.1:8081"
    fi

    BASELINE_COMPOSE=(docker compose -p "$PROJECT" -f "$RUNTIME_DIR/docker-compose.yml")
    services="$("${BASELINE_COMPOSE[@]}" config --services)"
    BASELINE_LIMITS="$RUNTIME_DIR/compose-limits.yml"
    {
      printf 'services:\n'
      while IFS= read -r service; do
        printf '  %s:\n    cpus: ${E2E_CPUS}\n    mem_limit: ${E2E_MEMORY}\n    container_name: %s-%s\n' \
          "$service" "$PROJECT" "$service"
      done <<< "$services"
    } > "$BASELINE_LIMITS"
    BASELINE_COMPOSE+=(-f "$BASELINE_LIMITS")

    docker build -t "${METHOD}-baseline:latest" "$BASELINE_DIR"
    BASELINE_STARTED="true"
    if [[ "$METHOD" == "pbft" ]]; then
      node_services=()
      for ((node_id = 0; node_id < PBFT_NODES; node_id++)); do
        node_services+=("pbft-node${node_id}")
      done
      "${BASELINE_COMPOSE[@]}" up -d "${node_services[@]}"
      wait_for_pbft_peer_mesh
      "${BASELINE_COMPOSE[@]}" up -d pbft-gateway
      wait_for_pbft_gateway
      gateway_ip="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${PROJECT}-pbft-gateway" 2>/dev/null)"
      if [[ -z "$gateway_ip" ]]; then
        echo "Could not determine the PBFT gateway container IP" >&2
        exit 1
      fi
      # Docker Desktop's embedded DNS can time out with a 36-replica mesh.
      # The gateway IP is stable for this run and avoids a DNS lookup per request.
      ENDPOINT="http://${gateway_ip}:8080"
    else
      "${BASELINE_COMPOSE[@]}" up -d
      wait_for_url "$ENDPOINT/health"
    fi
    ;;
  proposed)
    for tool in cometbft jq sed; do
      command -v "$tool" >/dev/null 2>&1 || { echo "The proposed-method setup requires '$tool' on the Ubuntu host" >&2; exit 1; }
    done

    bash "$SCRIPT_DIR/generate-proposed-overlays.sh" \
      "$L1_NODES" "$L2_NODES" "$CPUS" "$MEMORY" "$PROJECT" "$RUNTIME_L1" "$RUNTIME_L2" \
      "$WORKFLOWS" "$PACKAGE_ID" "$SIGNATURE" "$TIMEOUT"

    L1_MAX_SUBSCRIPTIONS="$CONCURRENCY"
    if [[ "$L1_MAX_SUBSCRIPTIONS" -gt "$WORKFLOWS" ]]; then
      L1_MAX_SUBSCRIPTIONS="$WORKFLOWS"
    fi
    if [[ "$L1_MAX_SUBSCRIPTIONS" -lt 5 ]]; then
      L1_MAX_SUBSCRIPTIONS=5
    fi
    (
      cd "$RUNTIME_L1"
      bash "$REPO_ROOT/layer-1/setup-l1-network.sh" -n "$L1_NODES" -s "$L1_MAX_SUBSCRIPTIONS"
    )
    (
      cd "$RUNTIME_L2"
      bash "$REPO_ROOT/layer-2/setup-l2-network.sh" -n "$L2_NODES"
    )
    # Native Windows CometBFT writes backslashes in relative paths in config.toml.
    # Those files are bind-mounted into Linux containers, where backslashes are literal characters.
    for ((index = 0; index < L1_NODES; index++)); do
      config_path="$RUNTIME_L1/node-config/node${index}/config/config.toml"
      sed -i 's#\\#/#g' "$config_path"
    done
    for ((index = 0; index < L1_NODES; index++)); do
      internal_port=$((5000 + index))
      host_port=$((L1_HTTP_PORT_BASE + index))
      sed -i "s|${internal_port}:${internal_port}|${host_port}:${internal_port}|" "$RUNTIME_L1/docker-compose.yml"
    done
    for ((index = 0; index < L2_NODES; index++)); do
      internal_port=$((7000 + index))
      host_port=$((L2_HTTP_PORT_BASE + index))
      sed -i "s|${internal_port}:7000|${host_port}:7000|" "$RUNTIME_L2/docker-compose.yml"
    done
    docker build -t l1-node:latest -f "$REPO_ROOT/layer-1/Dockerfile" "$REPO_ROOT/layer-1"
    PROPOSED_L1_STARTED="true"
    docker compose -p "$L1_PROJECT" \
      -f "$RUNTIME_L1/docker-compose.yml" \
      -f "$L1_LIMITS" up -d
    wait_for_url "http://127.0.0.1:${L1_HTTP_PORT_BASE}/l1/status"

    PROPOSED_L2_STARTED="true"
    docker compose --project-directory "$REPO_ROOT/layer-2" -p "$L2_PROJECT" \
      -f "$RUNTIME_L2/docker-compose.yml" \
      -f "$L2_LIMITS" up -d --build
    ENDPOINT="http://127.0.0.1:${L2_HTTP_PORT_BASE}"
    BENCHMARK_NODES="$L1_NODES"
    BENCHMARK_SHARDS="$L2_NODES"
    echo "L1 max subscriptions per client: $L1_MAX_SUBSCRIPTIONS"
    for ((index = 0; index < L2_NODES; index++)); do
      wait_for_url "http://127.0.0.1:$((L2_HTTP_PORT_BASE + index))/info"
    done
    ;;
esac

echo "Running $METHOD workload with ${CPUS} CPU and ${MEMORY} memory limits on each service container"
echo "Workflows=$WORKFLOWS concurrency=$CONCURRENCY"
if [[ "$METHOD" == "proposed" ]]; then
  echo "Proposed topology: L1=$L1_NODES validators L2=$L2_NODES shards"
fi

DOCKER_USER_ARGS=(--user "$(id -u):$(id -g)")
DOCKER_VOLUME_SOURCE="$OUT_DIR"
MSYS_PATH_CONVERSION=false
case "${OSTYPE:-}" in
  msys*|cygwin*)
    # Windows ACLs do not map Git Bash's synthetic UID/GID to container ownership.
    DOCKER_USER_ARGS=()
    DOCKER_VOLUME_SOURCE="$(cygpath -m "$OUT_DIR")"
    MSYS_PATH_CONVERSION=true
    ;;
esac

DOCKER_RUN_ARGS=(run --rm --network "$BENCHMARK_DOCKER_NETWORK" \
  --cpus="$CPUS" \
  --memory="$MEMORY" \
  "${DOCKER_USER_ARGS[@]}" \
  --volume "$DOCKER_VOLUME_SOURCE:/app/records" \
  thesis-e2e-benchmark:local \
  -method="$METHOD" \
  -url="$ENDPOINT" \
  -nodes="$BENCHMARK_NODES" \
  -shards="$BENCHMARK_SHARDS" \
  -shard-id="$SHARD_ID" \
  -n="$WORKFLOWS" \
  -concurrency="$CONCURRENCY" \
  -pkg="$PACKAGE_ID" \
  -sig="$SIGNATURE" \
  -timeout="$TIMEOUT")
BENCHMARK_STARTED="true"
if [[ "$MSYS_PATH_CONVERSION" == "true" ]]; then
  MSYS2_ARG_CONV_EXCL='*' docker "${DOCKER_RUN_ARGS[@]}"
else
  docker "${DOCKER_RUN_ARGS[@]}"
fi

echo "Run artifacts are in $OUT_DIR"
echo "Container log will be written to $LOG_PATH"
