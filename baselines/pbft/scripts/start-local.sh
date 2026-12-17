#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

NODES=4
CLEAN_DATA=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    -n|--nodes)
      NODES="$2"
      shift 2
      ;;
    --clean)
      CLEAN_DATA=true
      shift
      ;;
    *)
      echo "Usage: $0 [-n 4|7|10|13|16|19] [--clean]"
      exit 1
      ;;
  esac
done

cd "$BASE_DIR"

if [[ "$CLEAN_DATA" == "true" ]]; then
  "$SCRIPT_DIR/stop-local.sh" || true
  rm -rf "$BASE_DIR/data"
fi

if [[ ! -x "$BASE_DIR/bin/pbft-node" ]] || [[ ! -x "$BASE_DIR/bin/pbft-gateway" ]]; then
  echo "Building PBFT binaries..."
  mkdir -p "$BASE_DIR/bin"
  go mod tidy
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/pbft-node" ./cmd/node
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/pbft-gateway" ./cmd/gateway
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/pbft-benchmark" ./cmd/benchmark
fi

"$SCRIPT_DIR/setup-cluster.sh" -n "$NODES"

mkdir -p "$BASE_DIR/data/logs"
PID_FILE="$BASE_DIR/data/pids"
: > "$PID_FILE"

for i in $(seq 0 $((NODES - 1))); do
  "$BASE_DIR/bin/pbft-node" \
    --id="$i" \
    --config="$BASE_DIR/configs/cluster.host.json" \
    --data-dir="$BASE_DIR/data/node${i}" \
    > "$BASE_DIR/data/logs/node${i}.log" 2>&1 &
  echo $! >> "$PID_FILE"
done

for i in $(seq 0 $((NODES - 1))); do
  http_port=$((13000 + i))
  for _ in $(seq 1 40); do
    if curl -fsS "http://127.0.0.1:${http_port}/health" >/dev/null 2>&1; then
      break
    fi
    sleep 0.25
  done
done

"$BASE_DIR/bin/pbft-gateway" \
  --config="$BASE_DIR/configs/cluster.host.json" \
  --port=8080 \
  > "$BASE_DIR/data/logs/gateway.log" 2>&1 &
echo $! >> "$PID_FILE"

for _ in $(seq 1 40); do
  if curl -fsS "http://127.0.0.1:8080/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.25
done

echo "Local PBFT cluster running (n=${NODES}, f=$(( (NODES - 1) / 3 )))."
echo "  Gateway: http://127.0.0.1:8080"
echo "  Logs:    $BASE_DIR/data/logs/"
