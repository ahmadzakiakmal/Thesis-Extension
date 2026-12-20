#!/usr/bin/env bash
set -euo pipefail
GATEWAY_URL="${GATEWAY_URL:-http://127.0.0.1:8081}"
NODE0_URL="${NODE0_URL:-http://127.0.0.1:26000}"
NODE1_SHARD_URL="${NODE1_SHARD_URL:-http://127.0.0.1:26004}"
SHARDS="${SHARPER_SHARDS:-2}"
NODES_PER_SHARD="${SHARPER_NODES_PER_SHARD:-4}"
if (( SHARDS < 2 )); then echo "Workflow smoke test requires at least two shards." >&2; exit 1; fi

run_workflow() {
	local mode="$1" shard="$2" tag="$3" target_header session_id response partner
	partner=$(((shard + 1) % SHARDS))
	target_header="X-Target-Shards: ${shard}"
	if [[ "$mode" == "cross" ]]; then target_header="X-Target-Shards: ${shard},${partner}"; fi
  echo "Running ${mode} workflow from shard ${shard}."
	response=$(curl -fsS -X POST "$GATEWAY_URL/session/start" -H 'Content-Type: application/json' \
	  -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-start" \
    -d '{"operator_id":"OPR-001"}')
  session_id=$(echo "$response" | jq -er '.session_id')
	curl -fsS -X POST "$GATEWAY_URL/session/$session_id/scan" -H 'Content-Type: application/json' -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-scan" -d '{"package_id":"PKG-001"}' >/dev/null
	curl -fsS -X POST "$GATEWAY_URL/session/$session_id/validate" -H 'Content-Type: application/json' -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-validate" -d '{"package_id":"PKG-001","signature":"sig_acme_electronics_001"}' >/dev/null
	curl -fsS -X POST "$GATEWAY_URL/session/$session_id/qc" -H 'Content-Type: application/json' -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-qc" -d '{"passed":true,"issues":[]}' >/dev/null
	curl -fsS -X POST "$GATEWAY_URL/session/$session_id/label" -H 'Content-Type: application/json' -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-label" -d '{"courier_id":"CUR-001"}' >/dev/null
	response=$(curl -fsS -X POST "$GATEWAY_URL/session/$session_id/commit" -H 'Content-Type: application/json' -H "$target_header" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-commit" -d '{}')
  echo "$response" | jq -e '.status == "committed"' >/dev/null
  echo "  committed session ${session_id}"
  if [[ "$mode" == "cross" ]]; then
	  local left right
	  left=$(curl -fsS "$GATEWAY_URL/session/$session_id" -H "X-Shard-ID: ${shard}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-read-left" | jq -S '.')
	  right=$(curl -fsS "$GATEWAY_URL/session/$session_id" -H "X-Shard-ID: ${partner}" -H "X-Client-ID: sharper-smoke-${tag}" -H "X-Request-ID: ${tag}-read-right" | jq -S '.')
    [[ "$left" == "$right" ]]
  fi
}

run_workflow intra 0 intra
run_workflow cross 0 cross
echo "Node metrics check."
curl -fsS "$NODE0_URL/metrics/storage" | jq -e '.logical_state_bytes > 0 and .disk_bytes > 0' >/dev/null
curl -fsS "$NODE0_URL/metrics/network" | jq -e '.intra_shard_bytes > 0 and .cross_shard_bytes > 0' >/dev/null
curl -fsS "$NODE1_SHARD_URL/metrics/network" | jq -e '.cross_shard_bytes > 0' >/dev/null
echo "Intra-shard and cross-shard workflows and metrics passed."
