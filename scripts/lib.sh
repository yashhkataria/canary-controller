#!/usr/bin/env bash
# Shared helpers for reset.sh, experiment.sh and failover.sh.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CONTEXT="${KUBE_CONTEXT:-kind-canary}"
NAMESPACE="default"
APP="demo"
STEPS="[10,50,100]"
WARMUP="${WARMUP:-30}"
INTERVAL="${INTERVAL:-20s}"
ROLLOUT_TIMEOUT="${ROLLOUT_TIMEOUT:-1200}"
PROXY_PORT="${PROXY_PORT:-18001}"
PROXY="http://127.0.0.1:${PROXY_PORT}"
API="${PROXY}/api/v1/namespaces/canary-system/services/controller:80/proxy"
PROM="${PROXY}/api/v1/namespaces/monitoring/services/monitoring-kube-prometheus-prometheus:9090/proxy"
CSV="${CSV:-${ROOT}/docs/results.csv}"
CSV_HEADER="time,kind,image,rps,rollout_id,phase,detection_s,duration_s,canary_requests,canary_5xx,k6_requests,k6_failed_rate,gap_events_s,takeover_s,interval"

kc() { kubectl --context "$CONTEXT" "$@"; }

log() { printf '[%s] %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

die() { log "ERROR: $*"; exit 1; }

start_proxy() {
  if curl -sf "${PROXY}/api" >/dev/null 2>&1; then
    return
  fi
  kc proxy --port="$PROXY_PORT" >/dev/null 2>&1 &
  PROXY_PID=$!
  trap stop_proxy EXIT
  for _ in $(seq 1 50); do
    curl -sf "${PROXY}/api" >/dev/null 2>&1 && return
    sleep 0.2
  done
  die "kubectl proxy did not start on port ${PROXY_PORT}"
}

stop_proxy() {
  if [ -n "${PROXY_PID:-}" ]; then
    kill "$PROXY_PID" 2>/dev/null || true
  fi
}

api_get() {
  local out
  for _ in 1 2 3 4 5; do
    if out="$(curl -sf --max-time 10 "${API}$1")"; then
      printf '%s' "$out"
      return
    fi
    sleep 1
  done
  die "GET $1 failed"
}

api_post() {
  curl -s --max-time 10 -X POST -H 'Content-Type: application/json' -d "${2:-}" "${API}$1"
}

prom_query() {
  local out
  out="$(curl -sf --max-time 15 -G "${PROM}/api/v1/query" --data-urlencode "query=$1")" ||
    die "Prometheus query failed: $1"
  jq -r '.data.result[0].value[1] // "0"' <<<"$out"
}

cluster_now() { docker exec "${CLUSTER:-canary}-control-plane" date +%s.%N; }

active_rollouts() {
  api_get "/v1/rollouts?namespace=${NAMESPACE}&app=${APP}&limit=20" |
    jq -r '.items[] | select(.active) | .id'
}

create_rollout() {
  local body resp id
  body="$(jq -nc --arg ns "$NAMESPACE" --arg app "$APP" --arg image "$1" --argjson steps "$STEPS" \
    --arg interval "$INTERVAL" '{namespace: $ns, app: $app, image: $image, steps: $steps, analysis: {interval: $interval}}')"
  resp="$(api_post /v1/create-rollout "$body")"
  id="$(jq -r '.id // empty' <<<"$resp")"
  [ -n "$id" ] || die "create rollout failed: $resp"
  printf '%s' "$id"
}

wait_finished() {
  local id="$1" deadline=$((SECONDS + ROLLOUT_TIMEOUT)) r phase last=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    r="$(api_get "/v1/rollouts/${id}")"
    phase="$(jq -r .phase <<<"$r")"
    if [ "$phase" != "$last" ]; then
      log "rollout ${id}: ${phase}"
      last="$phase"
    fi
    if [ "$(jq -r .active <<<"$r")" = "false" ]; then
      printf '%s' "$phase"
      return
    fi
    sleep 2
  done
  die "rollout ${id} did not finish within ${ROLLOUT_TIMEOUT}s"
}

events() { api_get "/v1/rollouts/$1/events"; }

JQ_TS='def ts: (.[0:19] + "Z" | fromdate) + ((.[19:] | ltrimstr(".") | rtrimstr("Z")) as $f | if $f == "" then 0 else ("0." + $f | tonumber) end);'

event_time() {
  jq -r "${JQ_TS} [.items[] | select(.type == \"$2\" and (.message | test(\"${3:-.}\")))][0].at // empty | ts" <<<"$1"
}

seconds_between() { awk -v a="$1" -v b="$2" 'BEGIN { if (a == "" || b == "") print ""; else printf "%.1f", b - a }'; }

start_load() {
  log "starting k6 at $1 RPS"
  make -s -C "$ROOT" load RATE="$1" DURATION=60m >/dev/null
  kc -n default wait --for=condition=Ready pod -l job-name=k6-steady --timeout=120s >/dev/null
  log "warming up for ${WARMUP}s"
  sleep "$WARMUP"
}

stop_load() {
  kc -n default exec job/k6-steady -- kill -INT 1 >/dev/null 2>&1 || true
  for _ in $(seq 1 60); do
    if kc -n default logs job/k6-steady 2>/dev/null | grep -q '"k6_summary"'; then
      kc -n default logs job/k6-steady | grep '"k6_summary"' | tail -1
      return
    fi
    sleep 1
  done
  die "k6 did not print its summary"
}

canary_counts() {
  local id="$1" window="$2" sel all errors
  sel="namespace=\"${NAMESPACE}\",app=\"${APP}\",track=\"canary\",rollout_id=\"${id}\""
  all="sum(max_over_time(http_requests_total{${sel}}[${window}s])) or vector(0)"
  errors="sum(max_over_time(http_requests_total{${sel},code=~\"5..\"}[${window}s])) or vector(0)"
  printf '%s %s' "$(prom_query "$all")" "$(prom_query "$errors")"
}

append_csv() {
  if [ ! -s "$CSV" ]; then
    echo "$CSV_HEADER" >"$CSV"
  fi
  local IFS=,
  echo "$*,${INTERVAL}" >>"$CSV"
}
