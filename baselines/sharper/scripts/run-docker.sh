#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
SHARDS=2
NODES_PER_SHARD=4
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
    *) echo "Usage: $0 [-s shards] [-n nodes-per-shard] [--p2p-base port] [--client-base port] [--http-base port] [--gateway-port port]" >&2; exit 1 ;;
  esac
done
cd "$BASE_DIR"
compose() { if docker compose version >/dev/null 2>&1; then docker compose "$@"; else docker-compose "$@"; fi; }
bash "$SCRIPT_DIR/setup-cluster.sh" -s "$SHARDS" -n "$NODES_PER_SHARD" --p2p-base "$P2P_BASE" \
  --client-base "$CLIENT_BASE" --http-base "$HTTP_BASE" --gateway-port "$GATEWAY_PORT"
compose down --remove-orphans
docker build -t sharper-baseline:latest .
compose up -d

TOTAL=$((SHARDS * NODES_PER_SHARD))
for ((id=0; id<TOTAL; id++)); do
  port=$((HTTP_BASE + id)); ready=false
  for _ in $(seq 1 80); do if curl -fsS "http://127.0.0.1:${port}/health" >/dev/null 2>&1; then ready=true; break; fi; sleep 0.25; done
  if [[ "$ready" != "true" ]]; then echo "Replica ${id} failed health check. Inspect docker compose logs sharper-node${id}." >&2; exit 1; fi
done
ready=false
for _ in $(seq 1 80); do if curl -fsS "http://127.0.0.1:${GATEWAY_PORT}/health" >/dev/null 2>&1; then ready=true; break; fi; sleep 0.25; done
if [[ "$ready" != "true" ]]; then echo "Gateway failed health check. Inspect docker compose logs sharper-gateway." >&2; exit 1; fi
echo "SharPer Docker cluster is healthy (S=${SHARDS}, n_i=${NODES_PER_SHARD}, f_i=$(((NODES_PER_SHARD - 1) / 3)))."
curl -fsS "http://127.0.0.1:${GATEWAY_PORT}/health"
echo
