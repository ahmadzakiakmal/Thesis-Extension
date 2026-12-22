#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
SHARDS=2
NODES_PER_SHARD=4
BASE_P2P_PORT=24000
BASE_CLIENT_PORT=25000
BASE_HTTP_PORT=26000
GATEWAY_PORT=8081

while [[ $# -gt 0 ]]; do
  case "$1" in
    -s|--shards) SHARDS="$2"; shift 2 ;;
    -n|--nodes-per-shard) NODES_PER_SHARD="$2"; shift 2 ;;
    --p2p-base) BASE_P2P_PORT="$2"; shift 2 ;;
    --client-base) BASE_CLIENT_PORT="$2"; shift 2 ;;
    --http-base) BASE_HTTP_PORT="$2"; shift 2 ;;
    --gateway-port) GATEWAY_PORT="$2"; shift 2 ;;
    --output-dir) BASE_DIR="$2"; shift 2 ;;
    *) echo "Usage: $0 [-s shards] [-n nodes-per-shard] [--p2p-base port] [--client-base port] [--http-base port] [--gateway-port port] [--output-dir DIR]" >&2; exit 1 ;;
  esac
done

if (( SHARDS < 1 )); then echo "Error: shards must be >= 1" >&2; exit 1; fi
if (( NODES_PER_SHARD < 4 )) || (( (NODES_PER_SHARD - 1) % 3 != 0 )); then
  echo "Error: nodes-per-shard must satisfy n=3f+1 and be >=4" >&2; exit 1
fi
for port in "$BASE_P2P_PORT" "$BASE_CLIENT_PORT" "$BASE_HTTP_PORT" "$GATEWAY_PORT"; do
  if (( port < 1 || port > 65535 )); then echo "Error: port $port is outside 1..65535" >&2; exit 1; fi
done
TOTAL=$((SHARDS * NODES_PER_SHARD))
FAULTS=$(((NODES_PER_SHARD - 1) / 3))
for base in "$BASE_P2P_PORT" "$BASE_CLIENT_PORT" "$BASE_HTTP_PORT"; do
  if (( base + TOTAL - 1 > 65535 )); then
    echo "Error: port range beginning at $base exceeds 65535 for $TOTAL replicas" >&2
    exit 1
  fi
done
for ((left=0; left<3; left++)); do
  case "$left" in
    0) left_base=$BASE_P2P_PORT ;;
    1) left_base=$BASE_CLIENT_PORT ;;
    2) left_base=$BASE_HTTP_PORT ;;
  esac
  for ((right=left+1; right<3; right++)); do
    case "$right" in
      1) right_base=$BASE_CLIENT_PORT ;;
      2) right_base=$BASE_HTTP_PORT ;;
    esac
    if (( left_base <= right_base + TOTAL - 1 && right_base <= left_base + TOTAL - 1 )); then
      echo "Error: generated port ranges beginning at $left_base and $right_base overlap" >&2
      exit 1
    fi
  done
  if (( GATEWAY_PORT >= left_base && GATEWAY_PORT <= left_base + TOTAL - 1 )); then
    echo "Error: gateway port $GATEWAY_PORT overlaps the generated range beginning at $left_base" >&2
    exit 1
  fi
done
mkdir -p "$BASE_DIR/configs" "$BASE_DIR/results"

write_config() {
  local out="$1" mode="$2"
  {
    printf '{\n  "cluster_name": "sharper-s%d-n%d",\n' "$SHARDS" "$NODES_PER_SHARD"
    printf '  "num_shards": %d,\n  "nodes_per_shard": %d,\n  "f_per_shard": %d,\n' "$SHARDS" "$NODES_PER_SHARD" "$FAULTS"
    printf '  "conflict_timeout_ms": 500,\n  "view_change_timeout_ms": 5000,\n  "request_timeout_ms": 10000,\n  "conflict_mode": "standard",\n  "replicas": [\n'
    local id shard local_id host comma
    for ((id=0; id<TOTAL; id++)); do
      shard=$((id / NODES_PER_SHARD)); local_id=$((id % NODES_PER_SHARD)); host="127.0.0.1"
      if [[ "$mode" == "docker" ]]; then host="sharper-node${id}"; fi
      comma=","; if (( id == TOTAL - 1 )); then comma=""; fi
      printf '    {"id":%d,"shard_id":%d,"local_id":%d,"name":"sharper-shard%d-node%d","host":"%s","p2p_port":%d,"client_port":%d,"http_port":%d}%s\n' \
        "$id" "$shard" "$local_id" "$shard" "$local_id" "$host" \
        "$((BASE_P2P_PORT + id))" "$((BASE_CLIENT_PORT + id))" "$((BASE_HTTP_PORT + id))" "$comma"
    done
    printf '  ]\n}\n'
  } > "$out"
}

write_config "$BASE_DIR/configs/cluster.docker.json" docker
write_config "$BASE_DIR/configs/cluster.host.json" host
COMPOSE_FILE="$BASE_DIR/docker-compose.yml"
{
  printf 'services:\n'
  for ((id=0; id<TOTAL; id++)); do
    p2p=$((BASE_P2P_PORT + id)); client=$((BASE_CLIENT_PORT + id)); http=$((BASE_HTTP_PORT + id))
    cat <<EOF
  sharper-node${id}:
    image: sharper-baseline:latest
    container_name: sharper-node${id}
    environment:
      SHARPER_NODE_ID: "${id}"
      SHARPER_SHARDS: "${SHARDS}"
      SHARPER_NODES_PER_SHARD: "${NODES_PER_SHARD}"
      SHARPER_CLUSTER_CONFIG: "/app/configs/cluster.docker.json"
      SHARPER_DATA_DIR: "/app/data/node${id}"
      SHARPER_BIND_ALL: "true"
    ports:
      - "${p2p}:${p2p}"
      - "${client}:${client}"
      - "${http}:${http}"
    volumes:
      - ./configs:/app/configs:ro
      - sharper-data-${id}:/app/data/node${id}
    command: ["--id=${id}", "--config=/app/configs/cluster.docker.json", "--data-dir=/app/data/node${id}", "--bind-all=true"]
    networks: [sharper-network]

EOF
  done
  cat <<EOF
  sharper-gateway:
    image: sharper-baseline:latest
    container_name: sharper-gateway
    entrypoint: ["/usr/local/bin/sharper-gateway"]
    command: ["--config=/app/configs/cluster.docker.json", "--port=${GATEWAY_PORT}"]
    ports: ["${GATEWAY_PORT}:${GATEWAY_PORT}"]
    volumes:
      - ./configs:/app/configs:ro
    depends_on:
EOF
  for ((id=0; id<TOTAL; id++)); do printf '      - sharper-node%d\n' "$id"; done
  cat <<'EOF'
    networks: [sharper-network]

networks:
  sharper-network:
    driver: bridge

volumes:
EOF
  for ((id=0; id<TOTAL; id++)); do printf '  sharper-data-%d:\n' "$id"; done
} > "$COMPOSE_FILE"

echo "Generated SharPer configs for S=${SHARDS}, n_i=${NODES_PER_SHARD}, f_i=${FAULTS}."
echo "  $BASE_DIR/configs/cluster.docker.json"
echo "  $BASE_DIR/configs/cluster.host.json"
echo "  $COMPOSE_FILE"
