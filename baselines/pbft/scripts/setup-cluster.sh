#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

NODES=4
BASE_P2P_PORT=11000
BASE_CLIENT_PORT=12000
BASE_HTTP_PORT=13000
GATEWAY_PORT=8080
VIEW_CHANGE_TIMEOUT_MS=300000
REQUEST_TIMEOUT_MS=600000
WAIT_FOR_ALL_REPLIES=false
INTERNAL_NETWORK_ONLY=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    -n|--nodes)
      NODES="$2"
      shift 2
      ;;
    --output-dir)
      BASE_DIR="$2"
      shift 2
      ;;
    --view-change-timeout-ms)
      VIEW_CHANGE_TIMEOUT_MS="$2"
      shift 2
      ;;
    --request-timeout-ms)
      REQUEST_TIMEOUT_MS="$2"
      shift 2
      ;;
    --wait-for-all-replies)
      WAIT_FOR_ALL_REPLIES=true
      shift
      ;;
    --internal-network-only)
      INTERNAL_NETWORK_ONLY=true
      shift
      ;;
    *)
      echo "Usage: $0 [-n REPLICA_COUNT (minimum 4)] [--output-dir DIR] [--view-change-timeout-ms MS] [--request-timeout-ms MS] [--wait-for-all-replies] [--internal-network-only]"
      exit 1
      ;;
  esac
done

if [[ ! "$NODES" =~ ^[1-9][0-9]*$ || "$NODES" -lt 4 ]]; then
  echo "Error: PBFT cluster size must be an integer of at least 4, got '$NODES'."
  exit 1
fi
if [[ ! "$VIEW_CHANGE_TIMEOUT_MS" =~ ^[1-9][0-9]*$ || ! "$REQUEST_TIMEOUT_MS" =~ ^[1-9][0-9]*$ ]]; then
  echo "Error: PBFT timeout values must be positive integer milliseconds."
  exit 1
fi

FAULTS=$(( (NODES - 1) / 3 ))
mkdir -p "$BASE_DIR/configs" "$BASE_DIR/results"

write_cluster_json() {
  local out_file="$1"
  local host_mode="$2" # "docker" or "host"

  {
    echo "{"
    echo "  \"cluster_name\": \"pbft-n${NODES}\","
    echo "  \"n\": ${NODES},"
    echo "  \"f\": ${FAULTS},"
    echo "  \"checkpoint_interval\": 100,"
    echo "  \"watermark_window\": 1000,"
    echo "  \"view_change_timeout_ms\": ${VIEW_CHANGE_TIMEOUT_MS},"
    echo "  \"request_timeout_ms\": ${REQUEST_TIMEOUT_MS},"
    echo "  \"wait_for_all_replies\": ${WAIT_FOR_ALL_REPLIES},"
    echo "  \"replicas\": ["
    for i in $(seq 0 $((NODES - 1))); do
      local host="127.0.0.1"
      if [[ "$host_mode" == "docker" ]]; then
        host="pbft-node${i}"
      fi
      local p2p_port=$((BASE_P2P_PORT + i))
      local client_port=$((BASE_CLIENT_PORT + i))
      local http_port=$((BASE_HTTP_PORT + i))
      local comma=","
      if [[ "$i" -eq $((NODES - 1)) ]]; then
        comma=""
      fi
      echo "    {"
      echo "      \"id\": ${i},"
      echo "      \"name\": \"pbft-node${i}\","
      echo "      \"host\": \"${host}\","
      echo "      \"p2p_port\": ${p2p_port},"
      echo "      \"client_port\": ${client_port},"
      echo "      \"http_port\": ${http_port}"
      echo "    }${comma}"
    done
    echo "  ]"
    echo "}"
  } > "$out_file"
}

write_cluster_json "$BASE_DIR/configs/cluster.docker.json" "docker"
write_cluster_json "$BASE_DIR/configs/cluster.host.json" "host"

COMPOSE_FILE="$BASE_DIR/docker-compose.yml"
{
  echo "services:"
  for i in $(seq 0 $((NODES - 1))); do
    p2p_port=$((BASE_P2P_PORT + i))
    client_port=$((BASE_CLIENT_PORT + i))
    http_port=$((BASE_HTTP_PORT + i))
    cat <<EOF
  pbft-node${i}:
    image: pbft-baseline:latest
    container_name: pbft-node${i}
    environment:
      PBFT_NODE_ID: "${i}"
      PBFT_CLUSTER_CONFIG: "/app/configs/cluster.docker.json"
      PBFT_DATA_DIR: "/app/data/node${i}"
      PBFT_BIND_ALL: "true"
EOF
    if [[ "$INTERNAL_NETWORK_ONLY" != "true" ]]; then
      cat <<EOF
    ports:
      - "${p2p_port}:${p2p_port}"
      - "${client_port}:${client_port}"
      - "${http_port}:${http_port}"
EOF
    fi
    cat <<EOF
    volumes:
      - ./configs:/app/configs:ro
      - pbft-data-${i}:/app/data/node${i}
    command:
      - "--id=${i}"
      - "--config=/app/configs/cluster.docker.json"
      - "--data-dir=/app/data/node${i}"
      - "--bind-all=true"
    networks:
      - pbft-network

EOF
  done

  cat <<EOF
  pbft-gateway:
    image: pbft-baseline:latest
    container_name: pbft-gateway
    entrypoint: ["/usr/local/bin/pbft-gateway"]
    command:
      - "--config=/app/configs/cluster.docker.json"
      - "--port=${GATEWAY_PORT}"
      - "--timeout-ms=${REQUEST_TIMEOUT_MS}"
EOF
  if [[ "$INTERNAL_NETWORK_ONLY" != "true" ]]; then
    cat <<EOF
    ports:
      - "${GATEWAY_PORT}:${GATEWAY_PORT}"
EOF
  fi
  cat <<EOF
    volumes:
      - ./configs:/app/configs:ro
    depends_on:
EOF
  for i in $(seq 0 $((NODES - 1))); do
    echo "      - pbft-node${i}"
  done
  cat <<EOF
    networks:
      - pbft-network

networks:
  pbft-network:
    driver: bridge

volumes:
EOF
  for i in $(seq 0 $((NODES - 1))); do
    echo "  pbft-data-${i}:"
  done
} > "$COMPOSE_FILE"

echo "Generated PBFT cluster config for n=${NODES} (f=${FAULTS}):"
echo "  - $BASE_DIR/configs/cluster.docker.json"
echo "  - $BASE_DIR/configs/cluster.host.json"
echo "  - $COMPOSE_FILE"
