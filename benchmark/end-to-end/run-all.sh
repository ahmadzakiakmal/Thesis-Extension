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
  bash ./run-all.sh [--method all|pbft|sharper|proposed] [--cpus VALUE] [--memory VALUE]
                    [--l1-http-port-base VALUE] [--l2-http-port-base VALUE]

Runs the selected method for the 8, 12, 16, 20, 24, 28, 36, 40, 48, and
56-node scenarios. The default method is all, which runs SharPer, PBFT, and
the proposed method sequentially. Each run uses 100 workflows at concurrency
100. Results are saved directly in records/scenario-<total_nodes>/.

Options
  --method VALUE      all, pbft, sharper, or proposed (default all)
  --cpus VALUE        CPU limit per container (default 1.0)
  --memory VALUE      Memory limit per container (default 1g)
  --l1-http-port-base VALUE  Proposed L1 host HTTP port base (default 5000)
  --l2-http-port-base VALUE  Proposed L2 host HTTP port base (default 7000)
EOF
}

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

RUNS_PER_SCENARIO=3
if [[ "$METHOD" != "all" ]]; then
  RUNS_PER_SCENARIO=1
fi
TOTAL_RUNS=$((10 * RUNS_PER_SCENARIO))

printf 'Running all ten scenarios for method %s with %s CPU and %s memory per container\n' \
  "$METHOD" "$CPUS" "$MEMORY"
for total_nodes in 8 12 16 20 24 28 36 40 48 56; do
  printf '\n'
  bash ./run-scenario.sh "$total_nodes" --method "$METHOD" --cpus "$CPUS" --memory "$MEMORY" \
    --l1-http-port-base "$L1_HTTP_PORT_BASE" --l2-http-port-base "$L2_HTTP_PORT_BASE"
done
printf '\nCompleted all %s benchmark runs for method %s\n' "$TOTAL_RUNS" "$METHOD"
