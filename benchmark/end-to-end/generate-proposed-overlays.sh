#!/usr/bin/env bash
set -Eeuo pipefail

if [[ $# -ne 11 ]]; then
  echo "Usage: $0 <l1-nodes> <l2-nodes> <cpus> <memory> <project-prefix> <runtime-l1-dir> <runtime-l2-dir> <workflows> <package-prefix> <package-signature> <request-timeout>" >&2
  exit 2
fi

L1_NODES="$1"
L2_NODES="$2"
CPUS="$3"
MEMORY="$4"
PROJECT="$5"
RUNTIME_L1="$6"
RUNTIME_L2="$7"
WORKFLOWS="$8"
PACKAGE_PREFIX="$9"
PACKAGE_SIGNATURE="${10}"
REQUEST_TIMEOUT="${11}"
L1_NETWORK="${PROJECT}-l1_l1-network"
L1_LIMITS="$RUNTIME_L1/compose-limits.yml"
L2_LIMITS="$RUNTIME_L2/compose-limits.yml"

if [[ ! "$L1_NODES" =~ ^[1-9][0-9]*$ || "$L1_NODES" -lt 4 ]]; then
  echo "L1 validator count must be an integer of at least 4" >&2
  exit 2
fi
if [[ ! "$L2_NODES" =~ ^[1-9][0-9]*$ || "$L2_NODES" -gt 52 ]]; then
  echo "L2 shard count must be an integer from 1 through 52" >&2
  exit 2
fi
if [[ ! "$WORKFLOWS" =~ ^[1-9][0-9]*$ ]]; then
  echo "Workflow count must be a positive integer" >&2
  exit 2
fi
if [[ ${#WORKFLOWS} -gt 7 ]] || [[ "$WORKFLOWS" -gt 1000000 ]]; then
  echo "Workflow count cannot exceed 1000000" >&2
  exit 2
fi
if [[ -z "$PACKAGE_PREFIX" || -z "$PACKAGE_SIGNATURE" || -z "$REQUEST_TIMEOUT" ]]; then
  echo "Benchmark package prefix, signature, and request timeout must not be empty" >&2
  exit 2
fi
WORKFLOW_ID_DIGITS=${#WORKFLOWS}
if [[ "$WORKFLOW_ID_DIGITS" -lt 6 ]]; then
  WORKFLOW_ID_DIGITS=6
fi
MAX_PACKAGE_PREFIX_LENGTH=$((50 - 2 - WORKFLOW_ID_DIGITS))
if [[ ${#PACKAGE_PREFIX} -gt "$MAX_PACKAGE_PREFIX_LENGTH" ]]; then
  echo "Package prefix must be at most $MAX_PACKAGE_PREFIX_LENGTH characters" >&2
  exit 2
fi

# JSON strings are valid YAML scalars and preserve user-provided package values.
PACKAGE_PREFIX_YAML="$(jq -cn --arg value "$PACKAGE_PREFIX" '$value')"
PACKAGE_SIGNATURE_YAML="$(jq -cn --arg value "$PACKAGE_SIGNATURE" '$value')"
REQUEST_TIMEOUT_YAML="$(jq -cn --arg value "$REQUEST_TIMEOUT" '$value')"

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
shard_suffix_for_index() {
  local index="$1" suffix="" alphabet="abcdefghijklmnopqrstuvwxyz"
  while (( index >= 0 )); do
    suffix="${alphabet:$((index % 26)):1}${suffix}"
    index=$((index / 26 - 1))
  done
  printf '%s' "$suffix"
}
for ((index = 0; index < L2_NODES; index++)); do
  letter="$(shard_suffix_for_index "$index")"
  cat >> "$L2_LIMITS" <<EOF
  l2-shard-${letter}:
    cpus: ${CPUS}
    mem_limit: ${MEMORY}
    container_name: ${PROJECT}-l2-shard-${letter}
    environment:
      BENCHMARK_PACKAGE_COUNT: "${WORKFLOWS}"
      BENCHMARK_PACKAGE_PREFIX: ${PACKAGE_PREFIX_YAML}
      BENCHMARK_PACKAGE_SIGNATURE: ${PACKAGE_SIGNATURE_YAML}
      L1_REQUEST_TIMEOUT: ${REQUEST_TIMEOUT_YAML}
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
