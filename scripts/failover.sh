#!/usr/bin/env bash
# Stops the owning controller in the middle of a healthy rollout and records
# how long it took for a replica to take the rollout's lock again.
# Usage: scripts/failover.sh [RPS]
#   MODE=graceful (default) deletes the pod: preStop, SIGTERM, lock released
#   MODE=force deletes it with no grace period: no preStop, lock still released
#   MODE=kill sends SIGKILL to the process: a crash, the lock must expire

source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RPS="${1:-100}"
IMAGE="demo:v2"
MID_STEP="${MID_STEP:-10}"
MODE="${MODE:-graceful}"
[ "${FORCE:-0}" = "1" ] && MODE=force
case "$MODE" in graceful | force | kill) ;; *) die "MODE must be graceful, force or kill" ;; esac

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
if [ "$MODE" = kill ]; then
  NODE="$(kc -n canary-system get pod "$OWNER" -o jsonpath='{.spec.nodeName}')"
  CID="$(docker exec "$NODE" crictl ps --label "io.kubernetes.pod.name=${OWNER}" --name controller -q | head -1)"
  PID="$(docker exec "$NODE" crictl inspect --output go-template --template '{{.info.pid}}' "$CID")"
  KILLED_AT="$(cluster_now)"
  docker exec "$NODE" kill -KILL "$PID"
  log "sent SIGKILL to ${OWNER} (pid ${PID} on ${NODE})"
else
  DELETE_ARGS=(--wait=false)
  [ "$MODE" = force ] && DELETE_ARGS+=(--grace-period=0 --force)
  KILLED_AT="$(cluster_now)"
  kc -n canary-system delete pod "$OWNER" "${DELETE_ARGS[@]}" >/dev/null 2>&1
  log "deleted owner ${OWNER} (${MODE})"
fi

PHASE="$(wait_finished "$ID")"
sleep 5
SUMMARY="$(stop_load)"

EV="$(events "$ID")"
CREATED="$(event_time "$EV" Created)"
FINISHED="$(event_time "$EV" "$PHASE")"
TAKEOVER_AT="$(jq -r --arg old "$OWNER" "${JQ_TS}"' [.items[] | select(.type == "OwnerChanged" and (.message | startswith("owner " + $old + " ->")))][0].at // empty | ts' <<<"$EV")"
LAST_OLD="$(jq -r --argjson t "${TAKEOVER_AT:-0}" "${JQ_TS}"' [.items[] | select(.at | ts < $t)] | last | .at // empty | ts' <<<"$EV")"
if [ -z "$TAKEOVER_AT" ]; then
  TAKEOVER_AT="$(kc -n canary-system logs -l app=controller --since=15m --tail=-1 2>/dev/null |
    jq -R -r --arg id "$ID" --argjson t "$KILLED_AT" "${JQ_TS}"' fromjson? | select(.msg == "lock acquired" and .rollout_id == $id) | .time | ts | select(. > $t)' |
    sort -n | head -1)"
fi
GAP="$(seconds_between "$LAST_OLD" "$TAKEOVER_AT")"
TAKEOVER="$(seconds_between "$KILLED_AT" "$TAKEOVER_AT")"
DURATION="$(seconds_between "$CREATED" "$FINISHED")"
K6_REQ="$(jq -r .requests <<<"$SUMMARY")"
K6_FAILED="$(jq -r '.failed_rate * 1000000 | round / 1000000' <<<"$SUMMARY")"
KIND="failover"
[ "$MODE" != graceful ] && KIND="failover-${MODE}"

append_csv "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$KIND" "$IMAGE" "$RPS" "$ID" "$PHASE" \
  "" "$DURATION" "" "" "$K6_REQ" "$K6_FAILED" "$GAP" "$TAKEOVER"

cat <<EOF

Failover during rollout ${ID} (${KIND}, owner ${OWNER})
  final phase:                         ${PHASE}
  old owner's last event -> takeover:  ${GAP:-n/a} s
  owner stopped -> lock taken again:  ${TAKEOVER:-n/a} s
  rollout duration:                    ${DURATION} s
  k6 requests:                         ${K6_REQ}
  k6 failed rate:                      ${K6_FAILED}
EOF
