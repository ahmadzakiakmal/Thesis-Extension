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

Runs all three methods sequentially for the 8, 12, 16, 20, 24, 28, 36, 40,
48, and 56-node scenarios. Each run uses 100 workflows at concurrency 100.
Results are saved directly in records/scenario-<total_nodes>/.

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

printf 'Running all ten scenarios with %s CPU and %s memory per container\n' "$CPUS" "$MEMORY"
for total_nodes in 8 12 16 20 24 28 36 40 48 56; do
  printf '\n'
  bash ./run-scenario.sh "$total_nodes" --cpus "$CPUS" --memory "$MEMORY"
done
printf '\nCompleted all thirty benchmark runs\n'
