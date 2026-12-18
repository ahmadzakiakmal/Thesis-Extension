#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
RUNTIME="docker"
SHARDS_LIST="2 3 4"
NODES_LIST="4 7"
ITERATIONS=100
RATIOS="0.0,0.05,0.15,0.30"
CONCURRENCY_LIST="1 10 25 50 100"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --runtime) RUNTIME="$2"; shift 2 ;;
    -s|--shards) SHARDS_LIST="$2"; shift 2 ;;
    -n|--nodes-per-shard) NODES_LIST="$2"; shift 2 ;;
    --iterations) ITERATIONS="$2"; shift 2 ;;
    --ratios) RATIOS="$2"; shift 2 ;;
    --concurrency) CONCURRENCY_LIST="${2//,/ }"; shift 2 ;;
    *) echo "Usage: $0 [--runtime local|docker] [-s '2 3 4'] [-n '4 7'] [--iterations 100] [--ratios CSV] [--concurrency '1 100']" >&2; exit 1 ;;
  esac
done
if [[ "$RUNTIME" != "local" && "$RUNTIME" != "docker" ]]; then echo "Runtime must be local or docker." >&2; exit 1; fi
cd "$BASE_DIR"
mkdir -p "$BASE_DIR/bin" "$BASE_DIR/results"
go mod tidy
CGO_ENABLED=0 go build -o "$BASE_DIR/bin/sharper-benchmark" ./cmd/benchmark

for S in $SHARDS_LIST; do
  for N in $NODES_LIST; do
    if (( N < 4 )) || (( (N - 1) % 3 != 0 )); then echo "Skipping invalid n_i=${N}; expected 3f+1." >&2; continue; fi
    echo "Starting SharPer benchmark configuration S=${S}, n_i=${N}."
    if [[ "$RUNTIME" == "docker" ]]; then
      bash "$SCRIPT_DIR/run-docker.sh" -s "$S" -n "$N"
    else
      bash "$SCRIPT_DIR/start-local.sh" -s "$S" -n "$N" --clean
    fi
    for C in $CONCURRENCY_LIST; do
      "$BASE_DIR/bin/sharper-benchmark" -mode=ratio-sweep -shards="$S" -nodes-per-shard="$N" \
        -n="$ITERATIONS" -ratios="$RATIOS" -concurrency="$C" \
        -config="$BASE_DIR/configs/cluster.host.json" -out-dir="$BASE_DIR/results"
    done
    if [[ "$RUNTIME" == "docker" ]]; then
      if docker compose version >/dev/null 2>&1; then docker compose down --remove-orphans; else docker-compose down --remove-orphans; fi
    else
      bash "$SCRIPT_DIR/stop-local.sh"
    fi
  done
done

echo "SharPer benchmark sweeps completed. Results are in $BASE_DIR/results/"
ls -lht "$BASE_DIR/results" | head -n 20
