#!/usr/bin/env bash
# Runs one rollout of IMAGE under k6 load at RPS and records the result.
# Usage: scripts/experiment.sh IMAGE RPS

source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[ $# -eq 2 ] || die "usage: $0 IMAGE RPS"
IMAGE="$1"
RPS="$2"

start_proxy
"${ROOT}/scripts/reset.sh"
start_load "$RPS"

ID="$(create_rollout "$IMAGE")"
log "created rollout ${ID} of ${IMAGE}"
PHASE="$(wait_finished "$ID")"
sleep 5
SUMMARY="$(stop_load)"

EV="$(events "$ID")"
CREATED="$(event_time "$EV" Created)"
READY1="$(event_time "$EV" StepReady '^step 1 ')"
ROLLING_BACK="$(event_time "$EV" RollingBack)"
FINISHED="$(event_time "$EV" "$PHASE")"
DETECTION="$(seconds_between "$READY1" "$ROLLING_BACK")"
DURATION="$(seconds_between "$CREATED" "$FINISHED")"

sleep 15
WINDOW="$(awk -v a="$CREATED" -v b="$(cluster_now)" 'BEGIN { printf "%d", b - a + 30 }')"
read -r CANARY_REQ CANARY_5XX <<<"$(canary_counts "$ID" "$WINDOW")"
CANARY_REQ="$(printf '%.0f' "$CANARY_REQ")"
CANARY_5XX="$(printf '%.0f' "$CANARY_5XX")"
K6_REQ="$(jq -r .requests <<<"$SUMMARY")"
K6_FAILED="$(jq -r '.failed_rate * 1000000 | round / 1000000' <<<"$SUMMARY")"

append_csv "$(date -u +%Y-%m-%dT%H:%M:%SZ)" experiment "$IMAGE" "$RPS" "$ID" "$PHASE" \
  "$DETECTION" "$DURATION" "$CANARY_REQ" "$CANARY_5XX" "$K6_REQ" "$K6_FAILED" "" ""

cat <<EOF

Rollout ${ID} of ${IMAGE} at ${RPS} RPS
  final phase:          ${PHASE}
  detection time:       ${DETECTION:-n/a}${DETECTION:+ s} (canary ready at step 1 -> rollback decision)
  rollout duration:     ${DURATION} s
  canary requests:      ${CANARY_REQ} (5xx: ${CANARY_5XX})
  k6 requests:          ${K6_REQ}
  k6 failed rate:       ${K6_FAILED}
EOF
