#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
if [[ "$(pwd -P)" != "$SCRIPT_DIR" ]]; then
  echo "Run the benchmark scenario from $SCRIPT_DIR" >&2
  exit 2
fi

usage() {
  cat <<'EOF'
Usage
  bash ./run-scenario.sh <8|12|16|20|24|28|36|40|48|56> [--method all|pbft|sharper|proposed] [--cpus VALUE] [--memory VALUE]
    [--l1-http-port-base VALUE] [--l2-http-port-base VALUE]

Runs the selected method for one scenario. The default method is all, which
runs SharPer, PBFT, and the proposed method sequentially. Each method runs
100 workflows at concurrency 100 and saves its files under
records/scenario-<total_nodes>/.

Options
  --method VALUE      all, pbft, sharper, or proposed (default all)
  --cpus VALUE        CPU limit per container (default 1.0)
  --memory VALUE      Memory limit per container (default 1g)
  --l1-http-port-base VALUE  Proposed L1 host HTTP port base (default 5000)
  --l2-http-port-base VALUE  Proposed L2 host HTTP port base (default 7000)
EOF
}

if [[ $# -lt 1 ]]; then
  usage >&2
  exit 2
fi

TOTAL_NODES="$1"
shift
case "$TOTAL_NODES" in
  8|12|16|20|24|28|36|40|48|56) ;;
  -h|--help) usage; exit 0 ;;
  *) echo "Scenario must be one of 8, 12, 16, 20, 24, 28, 36, 40, 48, or 56 nodes" >&2; usage >&2; exit 2 ;;
esac

METHOD="all"
CPUS="1.0"
MEMORY="1g"
L1_HTTP_PORT_BASE="5000"
L2_HTTP_PORT_BASE="7000"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --method) METHOD="${2:?--method requires a value}"; shift 2 ;;
    --method=*) METHOD="${1#*=}"; shift ;;
    --cpus) CPUS="${2:?--cpus requires a value}"; shift 2 ;;
    --memory) MEMORY="${2:?--memory requires a value}"; shift 2 ;;
    --l1-http-port-base) L1_HTTP_PORT_BASE="${2:?--l1-http-port-base requires a value}"; shift 2 ;;
    --l2-http-port-base) L2_HTTP_PORT_BASE="${2:?--l2-http-port-base requires a value}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option '$1'" >&2; usage >&2; exit 2 ;;
  esac
done
case "$METHOD" in
  all|pbft|sharper|proposed) ;;
  *) echo "Method must be all, pbft, sharper, or proposed" >&2; usage >&2; exit 2 ;;
esac

SHARPER_SHARDS=$((TOTAL_NODES / 4))
PBFT_NODES="$TOTAL_NODES"
L1_NODES=4
L2_NODES=$((TOTAL_NODES - L1_NODES))
RESULT_DIR="$SCRIPT_DIR/records/scenario-$TOTAL_NODES"
COMMON_ARGS=(--cpus "$CPUS" --memory "$MEMORY" --n 100 --concurrency 100 --out-dir "$RESULT_DIR")

mkdir -p -- "$RESULT_DIR"
printf 'Running the %s-node scenario with %s CPU and %s memory per container\n' "$TOTAL_NODES" "$CPUS" "$MEMORY"
printf 'Topology: SharPer=%s shards x 4 replicas, PBFT=%s replicas, Proposed=%s L1 + %s L2\n' \
  "$SHARPER_SHARDS" "$PBFT_NODES" "$L1_NODES" "$L2_NODES"
printf 'Selected method: %s\n' "$METHOD"
printf 'Saving all method results to %s\n' "$RESULT_DIR"

if [[ "$METHOD" == "all" || "$METHOD" == "sharper" ]]; then
  bash ./run.sh sharper --sharper-shards "$SHARPER_SHARDS" --shard-id all "${COMMON_ARGS[@]}"
fi
if [[ "$METHOD" == "all" || "$METHOD" == "pbft" ]]; then
  bash ./run.sh pbft --pbft-nodes "$PBFT_NODES" "${COMMON_ARGS[@]}"
fi
if [[ "$METHOD" == "all" || "$METHOD" == "proposed" ]]; then
  bash ./run.sh proposed --l1-nodes "$L1_NODES" --l2-nodes "$L2_NODES" \
    --l1-http-port-base "$L1_HTTP_PORT_BASE" --l2-http-port-base "$L2_HTTP_PORT_BASE" "${COMMON_ARGS[@]}"
fi

printf 'Completed the %s-node scenario for method %s\n' "$TOTAL_NODES" "$METHOD"
