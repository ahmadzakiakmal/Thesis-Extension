#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

NODES=4

while [[ $# -gt 0 ]]; do
  case "$1" in
    -n|--nodes)
      NODES="$2"
      shift 2
      ;;
    *)
      echo "Usage: $0 [-n 4|7|10|13|16|19]"
      exit 1
      ;;
  esac
done

cd "$BASE_DIR"

compose_cmd() {
  if docker compose version >/dev/null 2>&1; then
    docker compose "$@"
  else
    docker-compose "$@"
  fi
}

echo "Stopping any previous PBFT containers..."
compose_cmd down -v 2>/dev/null || true

echo "Building pbft-baseline:latest Docker image..."
docker build -t pbft-baseline:latest .

"$SCRIPT_DIR/setup-cluster.sh" -n "$NODES"

echo "Starting PBFT cluster (n=${NODES}, f=$(( (NODES - 1) / 3 )))..."
compose_cmd up -d

echo "Waiting for replicas and gateway health..."
for i in $(seq 0 $((NODES - 1))); do
  http_port=$((13000 + i))
  for _ in $(seq 1 60); do
    if curl -fsS "http://127.0.0.1:${http_port}/health" >/dev/null 2>&1; then
      break
    fi
    sleep 0.5
  done
done

for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:8080/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done

echo "PBFT Docker cluster is healthy!"
curl -fsS "http://127.0.0.1:8080/health"
echo ""
