#!/usr/bin/env bash
# Deletes the owning controller pod in the middle of a healthy rollout and
# records how long the other replica took to take over.
# Usage: scripts/failover.sh [RPS]   (FORCE=1 kills the pod without a grace period)

source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RPS="${1:-100}"
IMAGE="demo:v2"
MID_STEP="${MID_STEP:-10}"

start_proxy
"${ROOT}/scripts/reset.sh"
start_load "$RPS"

ID="$(create_rollout "$IMAGE")"
log "created rollout ${ID} of ${IMAGE}"

deadline=$((SECONDS + ROLLOUT_TIMEOUT))
until [ -n "$(event_time "$(events "$ID")" StepReady '^step 2 ')" ]; do
  [ "$SECONDS" -lt "$deadline" ] || die "step 2 never became ready"
  sleep 2
done
sleep "$MID_STEP"

OWNER="$(api_get "/v1/rollouts/${ID}" | jq -r .owner)"
[ -n "$OWNER" ] && [ "$OWNER" != "null" ] || die "rollout ${ID} has no owner"
DELETE_ARGS=(--wait=false)
if [ "${FORCE:-0}" = "1" ]; then
  DELETE_ARGS+=(--grace-period=0 --force)
fi
KILLED_AT="$(cluster_now)"
kc -n canary-system delete pod "$OWNER" "${DELETE_ARGS[@]}" >/dev/null 2>&1
log "deleted owner ${OWNER}"

PHASE="$(wait_finished "$ID")"
sleep 5
SUMMARY="$(stop_load)"

EV="$(events "$ID")"
CREATED="$(event_time "$EV" Created)"
FINISHED="$(event_time "$EV" "$PHASE")"
TAKEOVER_AT="$(jq -r --arg old "$OWNER" "${JQ_TS}"' [.items[] | select(.type == "OwnerChanged" and (.message | startswith("owner " + $old + " ->")))][0].at // empty | ts' <<<"$EV")"
LAST_OLD="$(jq -r --argjson t "${TAKEOVER_AT:-0}" "${JQ_TS}"' [.items[] | select(.at | ts < $t)] | last | .at // empty | ts' <<<"$EV")"
GAP="$(seconds_between "$LAST_OLD" "$TAKEOVER_AT")"
TAKEOVER="$(seconds_between "$KILLED_AT" "$TAKEOVER_AT")"
DURATION="$(seconds_between "$CREATED" "$FINISHED")"
K6_REQ="$(jq -r .requests <<<"$SUMMARY")"
K6_FAILED="$(jq -r '.failed_rate * 1000000 | round / 1000000' <<<"$SUMMARY")"
KIND="failover"
[ "${FORCE:-0}" = "1" ] && KIND="failover-force"

append_csv "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$KIND" "$IMAGE" "$RPS" "$ID" "$PHASE" \
  "" "$DURATION" "" "" "$K6_REQ" "$K6_FAILED" "$GAP" "$TAKEOVER"

cat <<EOF

Failover during rollout ${ID} (${KIND}, deleted ${OWNER})
  final phase:                         ${PHASE}
  old owner's last event -> takeover:  ${GAP:-n/a} s
  pod deleted -> takeover:             ${TAKEOVER:-n/a} s
  rollout duration:                    ${DURATION} s
  k6 requests:                         ${K6_REQ}
  k6 failed rate:                      ${K6_FAILED}
EOF
