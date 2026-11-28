#!/usr/bin/env bash
# End-to-end check on a running cluster: a bad release must be rolled back
# and a good one promoted. Exits non-zero otherwise.

export CSV="${CSV:-$(mktemp -t e2e-results.XXXXXX)}"
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

RPS="${RPS:-100}"
failed=0

expect() {
  local image="$1" want="$2" got
  "${ROOT}/scripts/experiment.sh" "$image" "$RPS"
  got="$(tail -1 "$CSV" | cut -d, -f6)"
  if [ "$got" = "$want" ]; then
    log "PASS: ${image} ended ${got}"
  else
    log "FAIL: ${image} ended ${got:-unknown}, want ${want}"
    failed=1
  fi
}

expect demo:v2-bad RolledBack
expect demo:v2 Succeeded

make -s -C "$ROOT" load-stop >/dev/null 2>&1 || true
log "results: ${CSV}"
exit "$failed"
