#!/usr/bin/env bash
set -euo pipefail

GATEWAY_URL="${GATEWAY_URL:-http://127.0.0.1:8080}"
NODE0_URL="${NODE0_URL:-http://127.0.0.1:13000}"

echo "Testing Classical PBFT 6-Step Workflow via $GATEWAY_URL"
echo "=========================================================="

echo "[1/6] POST /session/start"
SESS_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/start" \
  -H "Content-Type: application/json" \
  -d '{"operator_id":"OPR-001"}')
SESSION_ID=$(echo "$SESS_RESP" | jq -r '.session_id')
if [[ -z "$SESSION_ID" || "$SESSION_ID" == "null" ]]; then
  echo "Failed to create session: $SESS_RESP"
  exit 1
fi
echo "  -> session_id=$SESSION_ID"

echo "[2/6] POST /session/$SESSION_ID/scan"
SCAN_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/$SESSION_ID/scan" \
  -H "Content-Type: application/json" \
  -d '{"package_id":"PKG-001"}')
echo "  -> status=$(echo "$SCAN_RESP" | jq -r '.status')"

echo "[3/6] POST /session/$SESSION_ID/validate"
VAL_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/$SESSION_ID/validate" \
  -H "Content-Type: application/json" \
  -d '{"package_id":"PKG-001","signature":"sig_acme_electronics_001"}')
echo "  -> status=$(echo "$VAL_RESP" | jq -r '.status') is_trusted=$(echo "$VAL_RESP" | jq -r '.is_trusted')"

echo "[4/6] POST /session/$SESSION_ID/qc"
QC_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/$SESSION_ID/qc" \
  -H "Content-Type: application/json" \
  -d '{"passed":true,"issues":[]}')
echo "  -> qc_id=$(echo "$QC_RESP" | jq -r '.qc_id') status=$(echo "$QC_RESP" | jq -r '.status')"

echo "[5/6] POST /session/$SESSION_ID/label"
LBL_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/$SESSION_ID/label" \
  -H "Content-Type: application/json" \
  -d '{"courier_id":"CUR-001"}')
echo "  -> label_id=$(echo "$LBL_RESP" | jq -r '.label_id') tracking_no=$(echo "$LBL_RESP" | jq -r '.tracking_no')"

echo "[6/6] POST /session/$SESSION_ID/commit"
COMMIT_RESP=$(curl -fsS -X POST "$GATEWAY_URL/session/$SESSION_ID/commit" \
  -H "Content-Type: application/json" \
  -d '{}')
echo "  -> tx_hash=$(echo "$COMMIT_RESP" | jq -r '.tx_hash') block_height=$(echo "$COMMIT_RESP" | jq -r '.block_height')"

echo ""
echo "Node 0 Storage & Network Metrics:"
curl -fsS "$NODE0_URL/metrics/storage" | jq '.'
curl -fsS "$NODE0_URL/metrics/network" | jq '.'
echo "Workflow test passed!"
