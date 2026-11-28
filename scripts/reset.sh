#!/usr/bin/env bash
# Puts the demo app back to its starting state: no active rollout,
# demo-stable on demo:v1 with 10 ready pods, demo-canary at 0.

source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

start_proxy

for id in $(active_rollouts); do
  log "aborting active rollout ${id}"
  api_post "/v1/rollouts/${id}/abort" >/dev/null
  wait_finished "$id" >/dev/null
done

log "resetting demo Deployments"
kc apply -k "${ROOT}/deploy/k8s/demo" >/dev/null
kc -n "$NAMESPACE" set image deployment/demo-stable demo=demo:v1 >/dev/null
kc -n "$NAMESPACE" scale deployment/demo-stable --replicas=10 >/dev/null
kc -n "$NAMESPACE" scale deployment/demo-canary --replicas=0 >/dev/null
kc -n "$NAMESPACE" rollout status deployment/demo-stable --timeout=180s >/dev/null
kc -n "$NAMESPACE" rollout status deployment/demo-canary --timeout=180s >/dev/null
kc -n canary-system rollout status deployment/controller --timeout=180s >/dev/null

log "reset done: demo-stable demo:v1 10/10, demo-canary 0"
