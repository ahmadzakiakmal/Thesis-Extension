#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
SHARDS=2
NODES_PER_SHARD=4
CLEAN_DATA=false
GATEWAY_PORT=8081
P2P_BASE=24000
CLIENT_BASE=25000
HTTP_BASE=26000

while [[ $# -gt 0 ]]; do
  case "$1" in
    -s|--shards) SHARDS="$2"; shift 2 ;;
    -n|--nodes-per-shard) NODES_PER_SHARD="$2"; shift 2 ;;
    --gateway-port) GATEWAY_PORT="$2"; shift 2 ;;
    --p2p-base) P2P_BASE="$2"; shift 2 ;;
    --client-base) CLIENT_BASE="$2"; shift 2 ;;
    --http-base) HTTP_BASE="$2"; shift 2 ;;
    --clean) CLEAN_DATA=true; shift ;;
    *) echo "Usage: $0 [-s shards] [-n nodes-per-shard] [--p2p-base port] [--client-base port] [--http-base port] [--gateway-port port] [--clean]" >&2; exit 1 ;;
  esac
done

cd "$BASE_DIR"
if [[ "$CLEAN_DATA" == "true" ]]; then
  bash "$SCRIPT_DIR/stop-local.sh" || true
  rm -rf "$BASE_DIR/data"
fi

if [[ ! -x "$BASE_DIR/bin/sharper-node" || ! -x "$BASE_DIR/bin/sharper-gateway" || ! -x "$BASE_DIR/bin/sharper-benchmark" ]]; then
  echo "Building SharPer binaries..."
  mkdir -p "$BASE_DIR/bin"
  go mod tidy
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/sharper-node" ./cmd/node
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/sharper-gateway" ./cmd/gateway
  CGO_ENABLED=0 go build -o "$BASE_DIR/bin/sharper-benchmark" ./cmd/benchmark
fi

bash "$SCRIPT_DIR/setup-cluster.sh" -s "$SHARDS" -n "$NODES_PER_SHARD" --p2p-base "$P2P_BASE" \
  --client-base "$CLIENT_BASE" --http-base "$HTTP_BASE" --gateway-port "$GATEWAY_PORT"
TOTAL=$((SHARDS * NODES_PER_SHARD))
mkdir -p "$BASE_DIR/data/logs"
PID_FILE="$BASE_DIR/data/pids"
: > "$PID_FILE"

for ((id=0; id<TOTAL; id++)); do
  "$BASE_DIR/bin/sharper-node" --id="$id" --config="$BASE_DIR/configs/cluster.host.json" \
    --data-dir="$BASE_DIR/data/node${id}" > "$BASE_DIR/data/logs/node${id}.log" 2>&1 &
  echo $! >> "$PID_FILE"
done

for ((id=0; id<TOTAL; id++)); do
  port=$((HTTP_BASE + id))
  ready=false
  for _ in $(seq 1 80); do
    if curl -fsS "http://127.0.0.1:${port}/health" >/dev/null 2>&1; then ready=true; break; fi
    sleep 0.25
  done
  if [[ "$ready" != "true" ]]; then echo "Replica ${id} did not become healthy. Check data/logs/node${id}.log" >&2; bash "$SCRIPT_DIR/stop-local.sh" || true; exit 1; fi
done

"$BASE_DIR/bin/sharper-gateway" --config="$BASE_DIR/configs/cluster.host.json" --port="$GATEWAY_PORT" \
  > "$BASE_DIR/data/logs/gateway.log" 2>&1 &
echo $! >> "$PID_FILE"
ready=false
for _ in $(seq 1 80); do
  if curl -fsS "http://127.0.0.1:${GATEWAY_PORT}/health" >/dev/null 2>&1; then ready=true; break; fi
  sleep 0.25
done
if [[ "$ready" != "true" ]]; then echo "Gateway did not become healthy. Check data/logs/gateway.log" >&2; bash "$SCRIPT_DIR/stop-local.sh" || true; exit 1; fi

echo "SharPer local cluster is running with S=${SHARDS}, n_i=${NODES_PER_SHARD}, f_i=$(((NODES_PER_SHARD - 1) / 3))."
echo "  Gateway: http://127.0.0.1:${GATEWAY_PORT}"
echo "  Logs:    $BASE_DIR/data/logs"
