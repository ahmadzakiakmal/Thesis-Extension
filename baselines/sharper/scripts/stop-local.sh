#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BASE_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
PID_FILE="$BASE_DIR/data/pids"
if [[ ! -f "$PID_FILE" ]]; then echo "No SharPer local PID file found."; exit 0; fi

while IFS= read -r pid; do
  [[ -n "$pid" ]] || continue
  if kill -0 "$pid" 2>/dev/null; then kill "$pid" 2>/dev/null || true; fi
done < "$PID_FILE"
sleep 1
while IFS= read -r pid; do
  [[ -n "$pid" ]] || continue
  if kill -0 "$pid" 2>/dev/null; then kill -9 "$pid" 2>/dev/null || true; fi
done < "$PID_FILE"
rm -f "$PID_FILE"
echo "Stopped the SharPer local cluster."
