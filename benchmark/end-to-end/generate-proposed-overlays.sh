#!/usr/bin/env bash
set -Eeuo pipefail

if [[ $# -ne 7 ]]; then
  echo "Usage: $0 <l1-nodes> <l2-nodes> <cpus> <memory> <project-prefix> <runtime-l1-dir> <runtime-l2-dir>" >&2
  exit 2
fi

L1_NODES="$1"
L2_NODES="$2"
CPUS="$3"
MEMORY="$4"
PROJECT="$5"
RUNTIME_L1="$6"
RUNTIME_L2="$7"
L1_NETWORK="${PROJECT}-l1_l1-network"
L1_LIMITS="$RUNTIME_L1/compose-limits.yml"
L2_LIMITS="$RUNTIME_L2/compose-limits.yml"

if [[ ! "$L1_NODES" =~ ^[1-9][0-9]*$ || "$L1_NODES" -lt 4 ]]; then
  echo "L1 validator count must be an integer of at least 4" >&2
  exit 2
fi
if [[ ! "$L2_NODES" =~ ^[1-9][0-9]*$ || "$L2_NODES" -gt 16 ]]; then
  echo "L2 shard count must be an integer from 1 through 16" >&2
  exit 2
fi

mkdir -p "$RUNTIME_L1" "$RUNTIME_L2"

cat > "$L1_LIMITS" <<EOF
services:
EOF
for ((index = 0; index < L1_NODES; index++)); do
  cat >> "$L1_LIMITS" <<EOF
  l1-node${index}:
    cpus: ${CPUS}
    mem_limit: ${MEMORY}
    container_name: ${PROJECT}-l1-node${index}
    environment:
      L1_SHARD_COUNT: "${L2_NODES}"
  l1-postgres${index}:
    cpus: ${CPUS}
    mem_limit: ${MEMORY}
    container_name: ${PROJECT}-l1-postgres${index}
EOF
done
cat >> "$L1_LIMITS" <<EOF
networks:
  l1-network:
    name: ${L1_NETWORK}
EOF

cat > "$L2_LIMITS" <<EOF
services:
EOF
letters=(a b c d e f g h i j k l m n o p)
for ((index = 0; index < L2_NODES; index++)); do
  letter="${letters[$index]}"
  cat >> "$L2_LIMITS" <<EOF
  l2-shard-${letter}:
    cpus: ${CPUS}
    mem_limit: ${MEMORY}
    container_name: ${PROJECT}-l2-shard-${letter}
  l2-postgres-${letter}:
    cpus: ${CPUS}
    mem_limit: ${MEMORY}
    container_name: ${PROJECT}-l2-postgres-${letter}
EOF
done
cat >> "$L2_LIMITS" <<EOF
networks:
  layer-1_l1-network:
    name: ${L1_NETWORK}
EOF

echo "Generated limits for ${L1_NODES} L1 validators and ${L2_NODES} L2 shards"
