# Scenarios and debugging

What the controller does in every situation we know of, how you can tell from the outside, and what to do about it. Each scenario says how we know:

- **Tested live:** triggered on the kind cluster on 2026-11-29 under 100 requests/s (unless the scenario is about missing traffic). Timings come from the rollout's own events. These runs used `interval` 10 s, `checksPerStep` 3 and `maxWait` 1 min to keep them short; with the defaults (20 s, 5 min) the same things happen, just later.
- **From the code:** not triggered; worked out from the code path, with the file named.

Start any investigation with the [debugging toolkit](#debugging-toolkit) at the end, and the [symptom table](#symptom--cause) right after the scenarios.

## How a rollout moves

```
Pending → Progressing → Analyzing ─┬→ (next step) Progressing → …
                                   ├→ Promoting → Succeeded
                                   └→ RollingBack → RolledBack
```

Every 2 s, the replica holding the rollout's Redis lock takes **one** action toward where the rollout should be (scale up, scale down, set an image, run a check, change phase), then looks again on the next tick. Every phase change is a version-checked MongoDB write plus an event. So the answer to "what is it doing?" is always in `GET /v1/rollouts/<id>` (`phase`, `reason`, `lastCheck`) and `GET /v1/rollouts/<id>/events`.

## Happy paths

### H1. A healthy release is promoted
**Tested live** (5 runs with the defaults, 5 with a 10 s interval, plus every e2e run in CI).

Each step: pods are scaled (grow first, shrink after the new pods are ready), `StepReady`, then a check every `interval`; 3 passes in a row move to the next step. After the last step comes `Promoting`: demo-stable gets the new image on 10 pods, then the canary goes to 0, then `Succeeded`.

- Default settings: 224 s, 0 failed requests out of about 26,000.
- 10 s interval: 132 s, 0 failed out of about 16,800, 0 false rollbacks in 5 runs.

### H2. Steps that don't end at 100%
**Tested live.** `steps: [10, 50]`: after step 2 passes, it promotes straight away (`Promoting: all 2 steps passed their checks`). The last step doesn't have to be 100; promotion always ends with the new version on all 10 stable pods.

### H3. Manual promote
**Tested live.** `POST /v1/rollouts/<id>/promote` during step 1 → `Promoting: promote requested by user; skipping remaining steps` → `Succeeded` 8 s later. It skips the remaining analysis, so use it only when you've judged the release yourself. Allowed from Progressing and Analyzing; otherwise 409 `cannot promote a rollout in phase …`.

### H4. Manual abort
**Tested live.** `POST /v1/rollouts/<id>/abort` in the middle of step 2 (5 canary, 5 stable) → `RollingBack: aborted by user` → `RolledBack` 5 s later. Stable is scaled back to 10 first, and only then is the canary scaled to 0, so capacity never dips. A second abort returns 409 `cannot abort a rollout in phase RollingBack`. Allowed from Pending, Progressing, Analyzing and Promoting.

### H5. Graceful controller hand-over (rolling update, `kubectl delete pod`)
**Tested live** (5 runs). The pod runs its 5 s preStop pause, gets SIGTERM, releases its locks; the other replica takes over on its next tick. Takeover 5.8 s, 0 failed requests, and the rollout finished in the normal time.

## Failures in the release itself

### R1. The new version returns errors
**Tested live** (`demo:v2-bad`, 20% errors, 10 runs). The first check fails: `step 1 (10%) failed: canary error rate 19.0% >= 2.0% and >= stable 0.0% + 1.0%`. Rollback starts immediately.

| | 20 s interval | 10 s interval |
| --- | --- | --- |
| Canary ready → rollback decision | 20.0 s | 10.0 s |
| Canary 5xx before it was back at 0 | 55 | 35 |
| Share of requests failed in that window | 1.5% | 1.3% |

**What to do:** block the release; hand the developers the image tag, the failing `Check` message and a dashboard screenshot.

### R2. The new version is slow
**Tested live** (`demo:v2-slow`, +800 ms, 10 runs). `step 1 (10%) failed: canary p99 995 ms >= 500 ms and >= stable 5 ms x 1.5`. Detected in 20.1 s (10.0 s with a 10 s interval). No request fails; about 275 requests (about 177 with 10 s) were simply slow.

### R3. The image tag doesn't exist (or the canary can't start: crash loop, failing readiness probe)
**Tested live** with `demo:v9-typo`. The canary pod sits in `ErrImagePull`, so the step never becomes ready and no check ever runs. After `maxWait` the controller gives up: `step 1 (10%) not ready after 1m0s` (5 min with the default `maxWait`), then rolls back in 4 s. Users are never affected: the canary pod never became ready, so the Service never sent it traffic.

**Debug:** `kubectl get pods -l app=demo,track=canary` and `kubectl describe pod <canary pod>` show the real cause (pull error, `CrashLoopBackOff`, probe failures). Kubernetes events expire after about an hour, so look early.

### R4. The canary is a little worse, but under the thresholds
**From the code** (`internal/analysis/decide.go`). Passes, by design. A canary fails only if it is over the absolute threshold *and* clearly worse than stable: for errors, at least `maxErrorRate` (2%) and at least stable + `errorMargin` (1 point); for latency, at least `maxP99Ms` (500 ms) and at least stable × `latencyFactor` (1.5). A canary at 1.5% errors, or at 300 ms p99, is promoted. Tighten the thresholds per rollout in `analysis` if that's too lenient for an app.

### R5. One bad check in an otherwise good step
**From the code** (`internal/rollout/checks.go`). With `failureLimit: 1` (the default), a single failed check rolls back: fast, but one noisy minute is enough. Failures are counted per step, not in a row; with `failureLimit: 2` a step survives one bad check, but its pass streak restarts. Passes must be in a row: a fail or an inconclusive check resets the streak.

## Failures around the release

### E1. Not enough traffic to judge
**Tested live** (load stopped). Every check is inconclusive: `canary served 0 requests in the last 1m, need 50`. After `maxWait` → `step 1 (10%) inconclusive for more than 1m0s: canary served 0 requests in the last 1m, need 50` → rolled back. It never promotes blind. Not a verdict on the release: restore traffic (or lower `minRequests` for a quiet app) and run the same rollout again.

### E2. Stable is already unhealthy
**Tested live** (stable on `demo:v2-bad`, rolling out the healthy `demo:v2`). Every check: `stable is also unhealthy (20.4% errors, p99 5 ms); not blaming the canary`, inconclusive. After `maxWait` it rolls back, which puts stable back on what it was running (`demo:v2-bad`): the controller restores the starting point; it never "fixes" stable. This is an incident in the app or its dependencies, not in the release. Fix stable first; any rollout started meanwhile won't promote.

### E3. Second rollout for the same app
**Tested live.** `409 {"error":"an active rollout already exists for default/demo"}`, enforced by MongoDB's unique partial index, so two API replicas can't both create one. Wait for the active one to finish or abort it. Different apps can roll out at the same time; each rollout has its own lock.

### E4. The Deployment doesn't exist (wrong app name, wrong namespace)
**Tested live** (`app: shop`). Ends at once: `RolledBack` with `cannot start: get default/shop-stable: deployment not found`. The controller expects `<app>-stable` and `<app>-canary` in the rollout's namespace.

### E5. The controller has no permission in that namespace
**Tested live** (namespace `monitoring`), before and after a fix. Now: ends at once, `RolledBack` with `cannot start: get monitoring/demo-stable: not allowed by RBAC: … cannot get resource "deployments" … in the namespace "monitoring"`. To roll out in a new namespace, add a Role and RoleBinding there (copy `deploy/k8s/controller/rbac.yaml`).

**Bug found and fixed here.** Before the fix, the rollout stayed `Pending` forever and abort couldn't end it; each replica logged `could not fence the deployments for this takeover; releasing the lock and retrying next tick` every 2 s. Before doing anything, a new owner stamps both Deployments (the Phase 6 fencing step), and `stamp()` in `internal/rollout/ownership.go` tolerated "not found" but not "forbidden", so the lock was released and retried for ever, and `start()`, which ends the rollout cleanly, never ran. Fix: a forbidden stamp is skipped like a missing Deployment (the controller can't write there, so there is nothing to fence), and `start()` reports the real reason. `TestForbiddenNamespaceEndsRollout` reproduces it. Deployed to kind, the rollout that had been stuck for 6.5 hours ended 2 s after the new controller started.

### E6. Someone edits the Deployments by hand during a rollout
**Tested live.** Scaling demo-canary to 4 by hand: back to 1 within 1 s. Setting demo-canary's image to `demo:v1` by hand: back to `demo:v2` within 2 s. The rollout carried on and succeeded. The controller is level-triggered: every tick it compares the cluster with the rollout's step and corrects any difference. So manual changes during a rollout don't stick; use abort or promote instead.

### E7. An autoscaler (HPA) on either Deployment
**From the code** (and the design doc's known limits). The HPA and the controller would each keep resetting replica counts, and the traffic split would be wrong. Don't put an HPA on `<app>-stable` or `<app>-canary`.

### E8. A Deployment is deleted in the middle of a rollout
**From the code** (`internal/rollout/reconcile.go`, `checks.go`). Every tick fails with `deployment not found` (logged as `reconcile failed; retrying next tick`). In Progressing, `maxWait` eventually starts a rollback, which can't finish either, so the rollout sticks in `RollingBack`; in Analyzing there is no timeout on that path, so it sticks in `Analyzing`. Recreate the Deployment (`kubectl apply -k deploy/k8s/demo`) and the controller carries on by itself.

### E9. A rollback that can't finish
**From the code.** `RollingBack` has no `maxWait`: it keeps trying until stable is back on 10 ready pods and the canary is at 0, because giving up there would leave users on a half-rolled-back app. If stable can't become ready (its own image is broken, no node capacity), the rollout stays in `RollingBack` and the dashboard's canary weight stays above 0. See "Stuck rollback" in [runbook.md](runbook.md).

## Failures in the controller's dependencies

### D1. Prometheus is down
**Tested live** (Prometheus scaled to 0 during step 1). Every check is inconclusive: `analysis failed: prometheus error rate query: … connection refused`. After `maxWait` → rolled back with that reason. It never promotes without evidence. Note that this cluster's Prometheus keeps no data on disk: after a restart it has no history, and checks need about a minute of new scrapes before they can pass.

### D2. MongoDB is down
**Tested live** (40 s outage during step 1). Both controller replicas turned not-ready (`/readyz`: `mongodb ping failed`), so the API stopped answering, and the engine logged `list active rollouts` failures: nothing moved, but nothing broke. Demo traffic carried on, because pods keep serving at whatever step they're on. After MongoDB was back, the next check came 46 s after the step's previous event, and the rollout went on to succeed. No state was lost: MongoDB keeps its data on a volume.

### D3. Redis is down
**Tested live** (40 s outage during step 1). The owner's lock renewal failed (`lock renewal failed; stopping work on this rollout`) and no replica could acquire a lock (`acquire lock` warnings), so the rollout paused: fail closed, no replica acts without a lock. Pods kept serving. When Redis came back, a replica took the lock and the rollout went on to succeed (a 46 s gap between events, as with MongoDB). A Redis restart that loses its data behaves like every lock expiring at once, and is fenced the same way.

### D4. Both controller replicas are down
**Tested live** (scaled to 0 for 45 s during step 1). The rollout froze at its step (1 canary, 9 stable pods, all serving). When replicas came back, a new pod took ownership (`OwnerChanged: … -> controller-…-v6dtx`) 59 s after the last event and the rollout succeeded. After 2 minutes down, `CanaryControllerDown` fires.

### D5. The controller that owns a rollout crashes (SIGKILL, OOM, node loss)
**Tested live** (5 runs, SIGKILL during step 2). The dead process can't release its lock, so the other replica waits for the 15 s TTL: lock taken again after a median of 12.3 s (10.4–14.9 s), 0 failed requests, rollout finished in its normal time. If the same pod restarts and wins the lock back itself, no `OwnerChanged` event is written (same owner name); the controller's `lock acquired` log line shows it.

### D6. The owner is force-deleted (`kubectl delete pod --force --grace-period=0`)
**Tested live** (5 runs). Not a crash: there's no preStop pause, but the process still gets SIGTERM and releases its lock, so the takeover is faster than a normal delete: median 2.3 s, 0 failed requests.

### D7. The owner freezes past its TTL (long GC pause, `SIGSTOP`, network partition) and wakes up
**Tested in Phase 6.** Another replica takes over after the TTL (about 15 s). When the frozen one wakes, every write it attempts is refused: MongoDB (stale `version`), Redis (renewal rejected) and Kubernetes (stale `resourceVersion`, because the new owner stamped the Deployments). It stops within a third of the TTL.

### D8. The whole machine sleeps (laptop lid closed)
**Observed by accident** during these tests. Every container froze together, so nothing failed, it just stopped. On wake, every lock had expired at the same moment, and ownership bounced between the two replicas three times in 2 s before settling, each change fenced and recorded as an `OwnerChanged` event, with no stray writes. The rollout then continued. Measurements spanning a sleep are worthless; keep the lid open during experiments.

### D9. The Kubernetes API server is unreachable or slow
**From the code.** Every Kubernetes call has a timeout; a failed reconcile is logged (`reconcile failed; retrying next tick`) and retried 2 s later. Nothing changes until the API answers again. Pods keep serving.

## API errors

All **tested live**. Errors are JSON: `{"error": "...", "fields": {...}}`.

| Request | Status | Message |
| --- | --- | --- |
| Malformed JSON | 400 | `invalid JSON body: unexpected EOF` |
| Unknown field | 400 | `invalid JSON body: json: unknown field "colour"` |
| Missing fields | 400 | `fields`: `app`, `image`, `namespace`, `steps`: `is required` |
| Step not a multiple of 10 | 400 | `steps[0] = 15: each step must be a multiple of 10 (10 replicas)` |
| Steps not increasing | 400 | `steps[1] = 10: steps must be strictly increasing` |
| Step over 100 | 400 | `steps[1] = 110: each step must be between 10 and 100` |
| Interval under 5 s | 400 | `analysis.interval`: `must be at least 5s` |
| `maxWait` under the interval | 400 | `analysis.maxWait`: `must be at least the interval` |
| Bad thresholds | 400 | one message per field, e.g. `analysis.maxErrorRate`: `must be between 0 and 1` |
| Bad duration (`"soon"`) | 400 | `invalid JSON body: invalid duration "soon"` |
| Body over 1 MiB | 413 | `request body must be at most 1048576 bytes` |
| Content-Type not JSON | 415 | `Content-Type must be application/json` |
| `POST /v1/rollouts` | 405 | create is `POST /v1/create-rollout` |
| Unknown rollout id | 404 | `rollout not found` |
| Malformed rollout id | 400 | `invalid rollout id` |
| List without `app` | 400 | `fields`: `app`: `is required` |
| Second active rollout for an app | 409 | `an active rollout already exists for default/demo` |
| Abort or promote in the wrong phase | 409 | `cannot abort a rollout in phase RolledBack` |

## Symptom → cause

| What you see | Most likely cause | Scenario |
| --- | --- | --- |
| `RolledBack`, reason `… failed: canary error rate …` | the release returns errors | R1 |
| `RolledBack`, reason `… failed: canary p99 …` | the release is slow | R2 |
| `RolledBack`, reason `step N … not ready after …` | canary pods never ready: bad tag, crash, probe | R3 |
| `RolledBack`, reason `promotion not ready after …` | the new version couldn't run as stable on 10 pods | R3, E9 |
| `RolledBack`, reason `… inconclusive … canary served N requests, need M` | too little traffic | E1 |
| `RolledBack`, reason `… inconclusive … stable is also unhealthy` | stable was already broken | E2 |
| `RolledBack`, reason `… inconclusive … analysis failed: prometheus …` | Prometheus down or failing | D1 |
| `RolledBack`, reason `cannot start: … not found` | wrong app or namespace | E4 |
| `RolledBack`, reason `aborted by user` | someone pressed abort | H4 |
| Stuck in `Pending` | no controller running, or Redis down | D4, D3 |
| `RolledBack`, reason `cannot start: … not allowed by RBAC` | no Role for the controller in that namespace | E5 |
| Stuck in `RollingBack` (or `Analyzing`, with `deployment not found` in the logs) | stable can't get back to 10 ready pods, or a Deployment was deleted | E8, E9 |
| Phase not changing, pods fine | controller, MongoDB or Redis down | D2, D3, D4 |
| API refuses connections or returns 503 | MongoDB down (pods not ready) or no controller pods | D2, D4 |
| `create` returns 409 | the app already has an active rollout | E3 |
| A manual `kubectl scale` keeps being undone | a rollout is active; that's the controller correcting it | E6 |
| Several `OwnerChanged` events close together | the cluster froze (sleep) or Redis lost its data, then locks were re-taken | D8, D3 |

## Debugging toolkit

Open the API (`make controller`) and Grafana (`make grafana`) first.

**1. The rollout itself: always the first stop.**

```bash
curl -s 'localhost:8081/v1/rollouts?namespace=default&app=demo&limit=1'
```

`phase`, `reason`, `lastCheck` (both tracks' error rate, p99 and request count), `stepChecks`, `owner`.

**2. Its timeline.**

```bash
curl -s localhost:8081/v1/rollouts/<id>/events
```

Every check with its numbers, every phase change, every owner change, with server timestamps. Gaps between events show pauses (D2–D4); `OwnerChanged` shows hand-overs.

**3. What Kubernetes thinks.**

```bash
kubectl get deploy -l app=demo -o wide
```

```bash
kubectl get pods -l app=demo -L track,rollout-id
```

```bash
kubectl get events -n default --sort-by=.lastTimestamp | tail -20
```

**4. What the controller did and why.**

```bash
kubectl -n canary-system logs -l app=controller --prefix --since=30m | grep <id>
```

Every line about a rollout has `rollout_id` and `owner`. Warnings to look for: `reconcile failed`, `lock renewal failed`, `acquire lock`, `could not fence`, `list active rollouts`, `not ready: mongodb ping failed`.

**5. The controller's dependencies.**

```bash
kubectl -n canary-system get pods
```

```bash
kubectl -n canary-system exec redis-0 -- redis-cli --scan --pattern 'lock:rollout:*'
```

```bash
kubectl -n canary-system exec mongodb-0 -- mongosh --quiet canary --eval 'db.rollouts.find({active: true}, {phase: 1, owner: 1, reason: 1})'
```

**6. The numbers the controller saw.** In Prometheus (`make prometheus`), the same query the controller runs, for one rollout:

```promql
sum by (track) (rate(http_requests_total{namespace="default",app="demo",rollout_id="<id>"}[1m]))
```

**7. Reproduce a release on its own.**

```bash
docker run --rm -p 18080:8080 -e TRACK=canary <canaryImage>
```

**8. Get back to a clean state.**

```bash
make reset
```

Aborts any active rollout, puts stable on `demo:v1` with 10 pods and the canary at 0, and waits for both controller replicas.
