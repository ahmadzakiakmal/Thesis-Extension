#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
if [[ "$(pwd -P)" != "$SCRIPT_DIR" ]]; then
  echo "Run the benchmark suite from $SCRIPT_DIR" >&2
  exit 2
fi

usage() {
  cat <<'EOF'
Usage
  bash ./run-all.sh [--cpus VALUE] [--memory VALUE]

Runs SharPer, PBFT, and the proposed method for the 8-node scenario, then
repeats that order for the 12-node scenario. Each run uses 100 workflows
at concurrency 100.

Options
  --cpus VALUE        CPU limit per container (default 1.0)
  --memory VALUE      Memory limit per container (default 1g)
EOF
}

CPUS="1.0"
MEMORY="1g"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --cpus) CPUS="${2:?--cpus requires a value}"; shift 2 ;;
    --memory) MEMORY="${2:?--memory requires a value}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option '$1'" >&2; usage >&2; exit 2 ;;
  esac
done

mkdir -p "$SCRIPT_DIR/records"
SUITE_DIR="$(mktemp -d "$SCRIPT_DIR/records/suite-$(date -u +%Y%m%dT%H%M%SZ)-XXXXXX")"
COMMON_ARGS=(--cpus "$CPUS" --memory "$MEMORY" --n 100 --concurrency 100)

run_scenario() {
  local scenario="$1" sharper_shards="$2" pbft_nodes="$3" l2_nodes="$4"
  local -a args=("${COMMON_ARGS[@]}" --out-dir "$SUITE_DIR/$scenario")

  printf '\nRunning the %s scenario\n' "$scenario"
  bash ./run.sh sharper --sharper-shards "$sharper_shards" --shard-id all "${args[@]}"
  bash ./run.sh pbft --pbft-nodes "$pbft_nodes" "${args[@]}"
  bash ./run.sh proposed --l1-nodes 4 --l2-nodes "$l2_nodes" "${args[@]}"
}

printf 'Saving suite results to %s\n' "$SUITE_DIR"
run_scenario 8-node 2 7 4
run_scenario 12-node 3 10 8
printf '\nCompleted all six benchmark runs. Results are in %s\n' "$SUITE_DIR"
