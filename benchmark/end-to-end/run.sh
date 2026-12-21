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
  --shard-id VALUE    SharPer shard ID (default 0)
  --pkg VALUE         Package ID (default PKG-001)
  --sig VALUE         Package signature
  --timeout VALUE     HTTP timeout such as 2m (default 2m)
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
SHARD_ID="0"
PACKAGE_ID="PKG-001"
SIGNATURE="sig_acme_electronics_001"
TIMEOUT="2m"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --cpus) CPUS="$2"; shift 2 ;;
    --memory) MEMORY="$2"; shift 2 ;;
    --n) WORKFLOWS="$2"; shift 2 ;;
    --concurrency) CONCURRENCY="$2"; shift 2 ;;
    --shard-id) SHARD_ID="$2"; shift 2 ;;
    --pkg) PACKAGE_ID="$2"; shift 2 ;;
    --sig) SIGNATURE="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option '$1'" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ ! "$WORKFLOWS" =~ ^[1-9][0-9]*$ || ! "$CONCURRENCY" =~ ^[1-9][0-9]*$ ]]; then
  echo "--n and --concurrency must be positive integers" >&2
  exit 2
fi
if [[ -z "$CPUS" || -z "$MEMORY" ]]; then
  echo "--cpus and --memory must be non-empty" >&2
  exit 2
fi

command -v docker >/dev/null 2>&1 || { echo "Docker is required" >&2; exit 1; }
docker compose version >/dev/null 2>&1 || { echo "Docker Compose v2 is required" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || { echo "curl is required on the Ubuntu host" >&2; exit 1; }

mkdir -p "$SCRIPT_DIR/records" "$SCRIPT_DIR/runtime"
docker build -f "$SCRIPT_DIR/Dockerfile" -t thesis-e2e-benchmark:local "$SCRIPT_DIR"

RUN_TAG="$(date -u +%Y%m%d%H%M%S)-$$"
PROJECT="e2e-${METHOD}-${RUN_TAG}"
E2E_PREFIX="$PROJECT"
E2E_CPUS="$CPUS"
E2E_MEMORY="$MEMORY"
export E2E_PREFIX E2E_CPUS E2E_MEMORY

ENDPOINT=""
BENCHMARK_NODES="0"
BENCHMARK_SHARDS="0"
PBFT_STARTED="false"
SHARPER_STARTED="false"
PROPOSED_L1_STARTED="false"
PROPOSED_L2_STARTED="false"
L1_PROJECT="${PROJECT}-l1"
L2_PROJECT="${PROJECT}-l2"
L1_NETWORK="${L1_PROJECT}_l1-network"
RUNTIME_L1="$SCRIPT_DIR/runtime/$RUN_TAG/l1"
LOG_PATH="$SCRIPT_DIR/records/${RUN_TAG}_${METHOD}_containers.log"

cleanup() {
  local exit_code=$?
  set +e
  if [[ "$METHOD" == "pbft" && "$PBFT_STARTED" == "true" ]]; then
    docker compose -p "$PROJECT" -f "$REPO_ROOT/baselines/pbft/docker-compose.yml" -f "$SCRIPT_DIR/compose.pbft-limits.yml" logs --no-color > "$LOG_PATH" 2>&1
    docker compose -p "$PROJECT" -f "$REPO_ROOT/baselines/pbft/docker-compose.yml" -f "$SCRIPT_DIR/compose.pbft-limits.yml" down --volumes --remove-orphans
  elif [[ "$METHOD" == "sharper" && "$SHARPER_STARTED" == "true" ]]; then
    docker compose -p "$PROJECT" -f "$REPO_ROOT/baselines/sharper/docker-compose.yml" -f "$SCRIPT_DIR/compose.sharper-limits.yml" logs --no-color > "$LOG_PATH" 2>&1
    docker compose -p "$PROJECT" -f "$REPO_ROOT/baselines/sharper/docker-compose.yml" -f "$SCRIPT_DIR/compose.sharper-limits.yml" down --volumes --remove-orphans
  elif [[ "$METHOD" == "proposed" ]]; then
    if [[ "$PROPOSED_L2_STARTED" == "true" ]]; then
      docker compose -p "$L2_PROJECT" -f "$REPO_ROOT/layer-2/docker-compose.yml" -f "$SCRIPT_DIR/compose.proposed-l2-limits.yml" logs --no-color > "$LOG_PATH" 2>&1
      docker compose -p "$L2_PROJECT" -f "$REPO_ROOT/layer-2/docker-compose.yml" -f "$SCRIPT_DIR/compose.proposed-l2-limits.yml" down --volumes --remove-orphans
    fi
    if [[ "$PROPOSED_L1_STARTED" == "true" ]]; then
      docker compose -p "$L1_PROJECT" -f "$RUNTIME_L1/docker-compose.yml" -f "$SCRIPT_DIR/compose.proposed-l1-limits.yml" logs --no-color >> "$LOG_PATH" 2>&1
      docker compose -p "$L1_PROJECT" -f "$RUNTIME_L1/docker-compose.yml" -f "$SCRIPT_DIR/compose.proposed-l1-limits.yml" down --volumes --remove-orphans
    fi
    case "$RUNTIME_L1" in
      "$SCRIPT_DIR"/runtime/*) rm -rf -- "$SCRIPT_DIR/runtime/$RUN_TAG" ;;
      *) echo "Refusing to remove unexpected runtime path $RUNTIME_L1" >&2 ;;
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

case "$METHOD" in
  pbft)
    docker build -t pbft-baseline:latest "$REPO_ROOT/baselines/pbft"
    PBFT_STARTED="true"
    docker compose -p "$PROJECT" \
      -f "$REPO_ROOT/baselines/pbft/docker-compose.yml" \
      -f "$SCRIPT_DIR/compose.pbft-limits.yml" up -d
    ENDPOINT="http://127.0.0.1:8080"
    wait_for_url "$ENDPOINT/health"
    ;;
  sharper)
    docker build -t sharper-baseline:latest "$REPO_ROOT/baselines/sharper"
    SHARPER_STARTED="true"
    docker compose -p "$PROJECT" \
      -f "$REPO_ROOT/baselines/sharper/docker-compose.yml" \
      -f "$SCRIPT_DIR/compose.sharper-limits.yml" up -d
    ENDPOINT="http://127.0.0.1:8081"
    wait_for_url "$ENDPOINT/health"
    ;;
  proposed)
    for tool in cometbft jq sed; do
      command -v "$tool" >/dev/null 2>&1 || { echo "The proposed-method setup requires '$tool' on the Ubuntu host" >&2; exit 1; }
    done

    mkdir -p "$RUNTIME_L1"
    (
      cd "$RUNTIME_L1"
      bash "$REPO_ROOT/layer-1/setup-l1-network.sh" -n 4
    )
    docker build -t l1-node:latest -f "$REPO_ROOT/layer-1/Dockerfile" "$REPO_ROOT/layer-1"
    export E2E_L1_NETWORK="$L1_NETWORK"
    PROPOSED_L1_STARTED="true"
    docker compose -p "$L1_PROJECT" \
      -f "$RUNTIME_L1/docker-compose.yml" \
      -f "$SCRIPT_DIR/compose.proposed-l1-limits.yml" up -d
    wait_for_url "http://127.0.0.1:5000/l1/status"

    PROPOSED_L2_STARTED="true"
    docker compose -p "$L2_PROJECT" \
      -f "$REPO_ROOT/layer-2/docker-compose.yml" \
      -f "$SCRIPT_DIR/compose.proposed-l2-limits.yml" up -d --build
    ENDPOINT="http://127.0.0.1:7000"
    BENCHMARK_NODES="4"
    BENCHMARK_SHARDS="2"
    wait_for_url "$ENDPOINT/info"
    ;;
esac

echo "Running $METHOD workload with ${CPUS} CPU and ${MEMORY} memory limits on each service container"
echo "Workflows=$WORKFLOWS concurrency=$CONCURRENCY"

docker run --rm --network host \
  --cpus="$CPUS" \
  --memory="$MEMORY" \
  --user "$(id -u):$(id -g)" \
  --volume "$SCRIPT_DIR/records:/app/records" \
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
  -timeout="$TIMEOUT" \
  -out-dir=/app/records

echo "Run artifacts are in $SCRIPT_DIR/records"
echo "Container log will be written to $LOG_PATH"
