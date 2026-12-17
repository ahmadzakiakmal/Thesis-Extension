#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

RUNTIME="docker"
SIZES="4 7 10 13 16 19"
ITERATIONS=100
SWEEP="1,10,25,50,100"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --runtime)
      RUNTIME="$2" # docker or local
      shift 2
      ;;
    --sizes)
      SIZES="$2"
      shift 2
      ;;
    -n|--iterations)
      ITERATIONS="$2"
      shift 2
      ;;
    --sweep)
      SWEEP="$2"
      shift 2
      ;;
    *)
      echo "Usage: $0 [--runtime docker|local] [--sizes \"4 7 10 13 16 19\"] [-n 100] [--sweep \"1,10,25,50,100\"]"
      exit 1
      ;;
  esac
done

cd "$BASE_DIR"
mkdir -p "$BASE_DIR/bin" "$BASE_DIR/results"

echo "Building pbft-benchmark..."
go mod tidy
CGO_ENABLED=0 go build -o "$BASE_DIR/bin/pbft-benchmark" ./cmd/benchmark

for N in $SIZES; do
  echo ""
  echo "########################################################"
  echo "  Running PBFT Benchmark Suite for n=${N} (f=$(( (N - 1) / 3 )))"
  echo "########################################################"

  if [[ "$RUNTIME" == "docker" ]]; then
    "$SCRIPT_DIR/run-docker.sh" -n "$N"
  else
    "$SCRIPT_DIR/start-local.sh" -n "$N" --clean
  fi

  # 1. Sequential 100-iteration latency benchmark (concurrency=1)
  "$BASE_DIR/bin/pbft-benchmark" \
    -mode=latency \
    -n="$ITERATIONS" \
    -nodes="$N" \
    -config="$BASE_DIR/configs/cluster.host.json" \
    -out-dir="$BASE_DIR/results"

  # 2. Concurrency sweep (e.g., 1,10,25,50,100)
  "$BASE_DIR/bin/pbft-benchmark" \
    -mode=sweep \
    -n="$ITERATIONS" \
    -sweep="$SWEEP" \
    -nodes="$N" \
    -config="$BASE_DIR/configs/cluster.host.json" \
    -out-dir="$BASE_DIR/results"

  if [[ "$RUNTIME" == "docker" ]]; then
    if docker compose version >/dev/null 2>&1; then
      docker compose down -v
    else
      docker-compose down -v
    fi
  else
    "$SCRIPT_DIR/stop-local.sh"
  fi
done

echo ""
echo "All PBFT benchmarks complete. Results saved in $BASE_DIR/results/"
ls -lht "$BASE_DIR/results/" | head -n 20
