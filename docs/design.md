# Design

This is the source of truth for how canary-controller works. Claude Code reads it every session; change it here first when a decision changes.

## Architecture

```mermaid
flowchart LR
  you["You: curl, scripts"] -->|REST| ctrl["Controller x2<br/>REST API + rollout engine"]
  ctrl -->|state| mongo[("MongoDB<br/>rollouts + events")]
  ctrl -->|locks| redis[("Redis<br/>lock per rollout")]
  ctrl -->|PromQL| prom["Prometheus<br/>5 s scrapes"]
  ctrl -->|scale, set image| k8s["Kubernetes API"]
  grafana["Grafana"] -->|queries| prom
  k6["k6 steady load"] -->|requests| svc["Service<br/>selects app=demo"]
  subgraph deps["Demo app Deployments"]
    stable["demo-stable<br/>current version"]
    canary["demo-canary<br/>new version"]
  end
  svc --> stable
  svc --> canary
  k8s -->|manages| deps
  prom -->|scrapes /metrics| deps
```

The controller never touches traffic directly. It scales Deployments through the Kubernetes API and asks Prometheus whether the canary is healthy.

## Traffic splitting: replica ratios, no service mesh

Two Deployments, `demo-stable` and `demo-canary`, both carry the label `app: demo`. One Service selects `app: demo`, so requests spread across ready pods of both, and the traffic share roughly equals the replica share. Total replicas: 10.

| Step | Canary weight | demo-canary pods | demo-stable pods |
| --- | --- | --- | --- |
| Start | 0% | 0 | 10 |
| 1 | 10% | 1 | 9 |
| 2 | 50% | 5 | 5 |
| 3 | 100% | 10 | 0 |
| Promote | — | 0 | 10 (now on the new image) |

Known limits:

- **Coarse:** with 10 pods, 10% is the smallest step.
- **Per connection, not per request:** kube-proxy balances connections. The load generator must open new connections (k6 `noConnectionReuse`) or the split skews.
- **No HPA:** an autoscaler on either Deployment would fight the controller.

Gateway API or a service mesh would fix the first two; that's a stretch goal.

## Rollout lifecycle: reconcile, don't replay

The rollout's desired state (current step, phase) lives in MongoDB. Every loop, the controller makes the cluster match it. Applying the same step twice changes nothing, so a crashed controller can simply resume from the stored state.

```mermaid
stateDiagram-v2
  [*] --> Pending
  Pending --> Progressing: worker takes the lock
  Progressing --> Analyzing: both Deployments ready
  Analyzing --> Progressing: step passed, next step
  Analyzing --> Promoting: last step passed
  Promoting --> Succeeded: stable runs new image
  Analyzing --> RollingBack: check failed or abort
  Progressing --> RollingBack: abort
  RollingBack --> RolledBack: canary scaled to 0
  Succeeded --> [*]
  RolledBack --> [*]
```

Capacity must never drop:

- **Promote:** set demo-stable's image to the new image, scale it to 10, wait until ready, then scale demo-canary to 0.
- **Roll back or abort:** scale demo-stable back to 10 first, wait until ready, then scale demo-canary to 0.

- **Within a step:** grow whichever Deployment needs more pods first, wait until it is ready, and only then shrink the other one. Moving from 10/0 to 9/1 means canary to 1, wait, then stable to 9.

Wait for both Deployments to report their desired ready replicas before judging a step. "Ready at N" means `observedGeneration ≥ generation` and `replicas`, `updatedReplicas`, `readyReplicas` and `availableReplicas` all equal N, so a status read just after a patch is never mistaken for the new state.

### How the engine reconciles

A worker scans active rollouts every 2 s (`ENGINE_INTERVAL`), least recently updated first, and reconciles each one with a 10 s deadline. Each reconcile reads the stored rollout and both Deployments, then does at most one thing: one patch, one phase change, or nothing yet. Doing it twice changes nothing, and phase changes are written only after the cluster has reached the state, so a restarted controller simply continues.

| Phase | Reconcile does | Next |
| --- | --- | --- |
| Pending | Record demo-stable's current image as `stableImage`, set `owner` | Progressing, step 0 |
| Progressing | Set demo-canary's image; canary = round(10 × weight / 100), stable = 10 − canary, applied with the capacity-safe order above | Analyzing when both are ready |
| Analyzing | Re-apply the step's replica counts if they drifted, then ask the analyzer | Next step, Promoting after the last, RollingBack on fail |
| Promoting | Stable to the new image and 10 pods, then canary to 0 | Succeeded |
| RollingBack | Stable back to `stableImage` (in case promotion had started) and 10 pods, then canary to 0 | RolledBack |

Once a step is ready, the engine runs an analysis check every `interval` (see Analysis rules).

**Safety nets.** If a step or a promotion is not ready within `maxWait` (for example an image that cannot be pulled), the rollout goes to RollingBack with the reason. If demo-stable or demo-canary is missing, or RBAC forbids access, the rollout ends as RolledBack before touching anything. A version conflict on a write means someone else changed the rollout first; the engine skips that tick and re-reads.

**Two engines at once.** While a controller pod is being replaced, the old pod keeps running through its preStop pause while the new one starts, so two engines can briefly reconcile the same rollout. The version check rejects whichever writes second. Phase 6 adds per-rollout Redis locks so this stops happening.

## Analysis rules

The demo app labels its own metrics with `track` (`stable` or `canary`), set from the `TRACK` env var. The PodMonitor also copies two pod labels onto every series (`podTargetLabels`): `app`, and `rollout-id` (as `rollout_id`).

**Which pods count.** `track` names a Deployment, not a version: right after one rollout ends, the previous canary's last minute of data is still in the window. So when the engine sets demo-canary's image it also sets the pod-template label `rollout-id=<rollout id>` in the same patch, and canary queries filter on it. Only this rollout's canary pods are judged; stable queries filter on `track="stable"` only. Every query is also scoped to the rollout's `namespace` and `app`.

The controller runs these queries for each track over a 1-minute window (shown for the canary; one query returns both tracks via `sum by (track)` and `or`):

```promql
# error rate (a track with no 5xx counts as 0, not as missing data)
(sum by (track) (rate(http_requests_total{namespace="default",app="demo",track="canary",rollout_id="<id>",code=~"5.."}[1m]))
  or (0 * sum by (track) (rate(http_requests_total{…same selector…}[1m]))))
  / sum by (track) (rate(http_requests_total{…same selector…}[1m]))

# p99 latency (seconds)
histogram_quantile(0.99,
  sum by (track, le) (rate(http_request_duration_seconds_bucket{…same selector…}[1m])))

# request count in the window
sum by (track) (increase(http_requests_total{…same selector…}[1m]))
```

Each check returns pass, fail or inconclusive. `decide(settings, stable, canary)` is a pure function applying these rules in order:

1. Canary served fewer than `minRequests` in the window → **inconclusive** (too little data).
2. Canary error rate ≥ `maxErrorRate` and ≥ stable's + `errorMargin` → **fail**.
3. Canary p99 ≥ `maxP99Ms` and ≥ stable's × `latencyFactor` → **fail**.
4. Stable is also over `maxErrorRate` or `maxP99Ms` → **inconclusive** (a shared problem: don't promote, and don't blame the canary).
5. Otherwise → **pass**.

A step passes after `checksPerStep` passing checks in a row. `failureLimit` failures trigger a rollback. Inconclusive for longer than `maxWait` also rolls back, with the reason recorded.

How the engine applies these, per step:

- The first check runs one `interval` after the step is ready, then one every `interval`. Checks pause while pods are being put back to the step's counts.
- **Passes must be in a row:** a fail or an inconclusive resets the streak. **Failures are counted per step**, not in a row. All counters reset when a step starts.
- The inconclusive timer starts at the first inconclusive and clears on any pass or fail.
- If Prometheus can't be reached or a query fails, the check is **inconclusive** with the error as its reason, so a long outage rolls back via `maxWait` rather than promoting blind.
- No separate wait for the window: the check that completes a streak comes at least `interval × checksPerStep` (60 s) after the step was ready, so it always looks at a full minute of the step's own traffic, while a failure can roll back at the first check.
- Missing data is never NaN: a track with no traffic (stable at the 100% step) reports 0 requests, 0% errors and p99 0, which leaves only the absolute thresholds in play.
- Comparisons allow 1e-9 for floating-point rounding, so a value exactly at a threshold counts as reaching it.

Each check is stored as `lastCheck` together with the step's counters (`stepChecks`) in one version-guarded write, and as a `Check` event whose metrics hold both tracks' numbers. A phase change caused by the check goes in the same write with its own event.

| Setting | Starting value | Why |
| --- | --- | --- |
| interval | 20 s | Time between checks |
| checksPerStep | 3 | About 1 minute of evidence per step |
| failureLimit | 1 | Fast rollback; raise to 2 if checks flap |
| maxErrorRate | 0.02 | 2% errors |
| errorMargin | 0.01 | Canary must be clearly worse than stable |
| maxP99Ms | 500 | The demo app normally answers in a few ms |
| latencyFactor | 1.5 | Canary p99 at least 1.5× stable's |
| minRequests | 50 | Avoids judging on a handful of requests |
| maxWait | 5 min | Inconclusive cap per step |

These are starting values, not tuned ones. Phase 8 measured them as they are (see Experiments); changing them is a separate tuning experiment. Prometheus scrapes every 5 s, so a 1-minute window covers 12 scrapes.

## Kubernetes access (RBAC)

The controller's ServiceAccount (`canary-system/controller`) gets a Role in each namespace it may roll out in, currently only `default`:

| Resource | Verbs |
| --- | --- |
| `deployments` | `get`, `patch` (read status, set the container image) |
| `deployments/scale` | `get`, `patch` (set replicas) |

Nothing else: no `list`, `create`, `update` or `delete`, no pods or Secrets, no other namespace. Replica changes are merge patches on the `scale` subresource; image changes are strategic-merge patches on the one container (or the one named after the app). Deployments are found by name: `<app>-stable` and `<app>-canary`.

## Data model (MongoDB)

**`rollouts`**

| Field | Type | Notes |
| --- | --- | --- |
| `_id` | ObjectID | Rollout id |
| `namespace`, `app` | string | Target, e.g. `default`, `demo` |
| `stableImage`, `canaryImage` | string | Images before and after |
| `steps` | []int | Weights, e.g. `[10, 50, 100]` |
| `currentStep` | int | Index into `steps` |
| `phase` | string | One of the lifecycle phases above |
| `analysis` | object | The settings above |
| `lastCheck` | object | Time, both tracks' error rate, p99 and request count, verdict, reason |
| `stepChecks` | object | This step's `passes` (in a row), `failures`, `inconclusiveSince`, `lastAt` |
| `active` | bool | True until Succeeded or RolledBack |
| `owner` | string | Replica holding the lock |
| `version` | int | Optimistic concurrency / fencing token |
| `reason` | string | Why it rolled back, if it did |
| `stepStartedAt` | time | When the current step became ready (start of its analysis) |
| `waitingSince` | time | When the engine started waiting for pods to become ready; compared with `maxWait` |
| `createdAt`, `updatedAt`, `finishedAt` | time | |

**`events`**: `rolloutId`, `at`, `type`, `message`, `metrics`. The audit trail; every phase change, check and rollback writes one.

**Indexes**

- Unique partial index on `{namespace, app}` where `active: true`: at most one active rollout per app, enforced by the database. The API maps the duplicate-key error to 409.
- `{active: 1, updatedAt: 1}` for the worker's scan.
- `{rolloutId: 1, at: 1}` on `events`.

**Writes:** every update filters on `{_id, version}` and increments `version`. If nothing matched, someone else changed the rollout first, and this replica stops working on it.

## High availability (Redis)

The controller runs as 2 replicas, spread across nodes, with a PodDisruptionBudget (`minAvailable: 1`). Each replica scans active rollouts every 2 s and drives only the ones it holds a lock for:

- **Acquire:** `SET lock:rollout:<id> <replica-id>:<random> NX PX <LOCK_TTL>` (15 s by default). The random 16-byte token tells two processes with the same pod name apart (a restarted container).
- **Renew:** every `LOCK_TTL / 3` (5 s), with a Lua script that extends the TTL only if the value is still yours. If renewal fails (rejected or a Redis error), stop working on that rollout at once: its context is cancelled, so in-flight Kubernetes, MongoDB and Prometheus calls abort.
- **Release:** a Lua compare-and-delete, when the rollout finishes and on shutdown, so the other replica takes over at once instead of waiting for the TTL.

Ownership is sticky: a replica keeps a rollout's lock while the rollout is active. When it acquires a rollout whose `owner` is another replica (or none), it records itself as `owner` through the version-guarded update and writes an `OwnerChanged` event, so every takeover is in the audit trail.

If a replica dies without releasing, its lock expires within `LOCK_TTL` and another replica resumes from MongoDB. If Redis is unreachable, no replica can acquire or renew, so rollouts pause (fail closed); the API stays up and `/readyz` still checks only MongoDB. Each replica exposes `canary_lock_acquired_total`, `canary_lock_lost_total{reason}`, `canary_lock_released_total`, `canary_locks_held` and `canary_lock_errors_total{op}` on `/metrics`.

### Fencing: what a replica that pauses past its TTL can and can't do

A replica that pauses past its TTL (a long GC pause, `SIGSTOP`, a network partition) may still think it owns the lock when it wakes. Its lock has expired and another replica has taken over. Every place it could still write is fenced:

- **MongoDB.** Every write filters on `{_id, version}`; the paused replica's write carries an old version and is rejected.
- **Events.** They are written only after a successful version-guarded update.
- **Redis.** Its next renewal is rejected (the value is no longer its own), so it stops within `LOCK_TTL / 3`.
- **Kubernetes.** Every patch carries the Deployment's `resourceVersion` from the read it was based on (a precondition: the API server returns 409 Conflict if the Deployment changed since). And every time a replica acquires a rollout's lock, before doing anything else, it stamps both Deployments with the annotation `canary-controller/owner: <replica-id>:<token>` (its lock value). That stamp changes their `resourceVersion`, so any patch the previous owner was still holding is refused. A 409 is never an error that changes the rollout: the engine re-reads on the next tick (level-triggered), so the same check also covers ordinary races such as the Deployment controller updating status between our read and our patch.

If the stamp fails for any reason other than a missing Deployment or a missing permission, the replica releases the lock and retries on the next tick rather than act unfenced. A missing Deployment or permission is skipped: the controller can't write there, so there is nothing to fence, and the start check then ends the rollout with that reason.

What remains: a stale write that reached the API server before the takeover stamp is a legitimate write at that moment, and the new owner reconciles from whatever state it finds. A Redis restart that loses its data behaves like an expired lock and is fenced the same way.

Background reading: Martin Kleppmann, "How to do distributed locking".

## Observability

### Controller metrics

Every replica exposes these on `/metrics`; a PodMonitor (`deploy/k8s/controller/podmonitor.yaml`) scrapes both every 5 s.

| Metric | Type | Labels | Recorded when |
| --- | --- | --- | --- |
| `canary_rollouts_total` | counter | `rollout_namespace`, `app`, `result` (`succeeded`, `rolled_back`) | a rollout finishes, after its final version-guarded write succeeds (so exactly once) |
| `canary_rollout_duration_seconds` | histogram | `result` | same moment: `finishedAt − createdAt` (buckets 30 s to 1 h) |
| `canary_analysis_checks_total` | counter | `verdict` (`pass`, `fail`, `inconclusive`) | each check whose write succeeded |
| `canary_active_rollouts` | gauge | | each scan: active rollouts in MongoDB (every replica reports the same number; dashboards take the max) |
| `canary_weight_percent` | gauge | `app` | each reconcile by the rollout's owner: ready canary pods ÷ 10 × 100 (the actual share, not the target). The owner deletes the series when it releases or loses the lock |
| `canary_lock_acquisitions_total` | counter | | a rollout lock is won |
| `canary_lock_losses_total` | counter | `reason` (`renew_rejected`, `renew_error`) | a held lock is lost |
| `canary_lock_released_total`, `canary_locks_held`, `canary_lock_errors_total{op}` | | | see High availability |

Every known label value is created at 0 when the controller starts, and each app's two outcome series are created at 0 as soon as a replica sees one of its rollouts active. A labelled counter otherwise comes into existence at its first increment, already at 1, and `increase()` / `rate()` see no change: the first rollback after every restart would never raise an alert or show on the dashboard. (A rollout that ends within its first scan can still be missed; those are configuration errors such as a missing Deployment.)

Metric labels never use names Prometheus sets from the scrape target (`namespace`, `pod`, `job`, `instance`, …): on a clash Prometheus keeps the target's value and renames ours to `exported_<name>`. That is why the rollout's namespace is `rollout_namespace`; `namespace` on these series is the controller's own (`canary-system`).

### Logs

JSON via `log/slog`. Every line carries `owner` (the replica's pod name). Every line about a rollout also carries `rollout_id`: engine, lock, check and abort/promote lines, and request-log lines for `/v1/rollouts/{id}…` paths or a create whose `Location` names the new rollout.

### Dashboard and alerts

`deploy/monitoring/dashboards/canary-rollouts.json` is shipped as a ConfigMap labelled `grafana_dashboard: "1"`; the kube-prometheus-stack Grafana sidecar loads it. It is provisioned from the repo, so edits in Grafana's UI are not saved back. Panels: requests per second, error rate and p99 by track; canary weight over time; rollout outcomes; active rollouts; checks by verdict; rollout duration; locks per replica. Locally Grafana allows anonymous read-only (Viewer) access.

Alert rules (`deploy/k8s/controller/alerts.yaml`): `CanaryRolledBack` (per app: a rollout of `rollout_namespace/app` rolled back in the last 5 minutes; its description links to that app's latest rollout in the API and to the dashboard filtered to the app), `CanaryControllerDown` (no controller scraped for 2 minutes), `CanaryLockLosses` (more than 2 lock losses in 10 minutes), alongside the demo app's own rules. Every alert has a `runbook_url` pointing at its section of `docs/runbook.md`, the step-by-step guide for whoever receives it. Alertmanager emails `Canary*` and `Demo*` alerts through an SMTP server when a git-ignored `deploy/monitoring/values.local.yaml` is present (see README); the SMTP password lives in the Kubernetes Secret `monitoring/alertmanager-smtp`, never in the repo.

## Experiments

`scripts/` runs repeatable measurements against the local cluster; results go to `docs/results.csv` (one row per run) and medians to `docs/results.md`.

| Script | What it does |
| --- | --- |
| `reset.sh` | Aborts any active rollout, puts `demo-stable` on `demo:v1` with 10 ready pods and `demo-canary` at 0, waits for the controller to be 2/2 |
| `experiment.sh IMAGE RPS` | Reset, k6 at RPS with a 30 s warm-up, one rollout of IMAGE with the default analysis settings, then the measurements below |
| `failover.sh [RPS]` | Reset, k6, a `demo:v2` rollout; 10 s into step 2's analysis it stops the rollout's owner: `MODE=graceful` deletes the pod, `force` deletes it with no grace period (no preStop, but the lock is still released), `kill` sends SIGKILL to the process on its node (the lock must expire) |

`INTERVAL` (default `20s`) sets the analysis interval of the rollouts the scripts start, and is recorded in each CSV row.

How each number is taken:

- **Detection time:** `StepReady` event of step 1 → `RollingBack` event (both server-side timestamps).
- **Canary requests and 5xx:** `sum(max_over_time(http_requests_total{…, track="canary", rollout_id="<id>"}[window]))`, with and without `code=~"5.."`, queried 15 s after the rollout finished. Each canary pod is new and carries the rollout's id, so the raw counter is exactly what that rollout's canary served; up to one 5 s scrape before a pod stopped can be missed.
- **k6 failed rate:** k6's own `http_req_failed` for the whole run, printed as one JSON line by `handleSummary` when the script stops k6 with SIGINT.
- **Takeover time:** the cluster's clock when the owner is stopped → the `OwnerChanged` event naming the old owner, or, when the killed pod restarts and wins its own lock back (no owner change, so no event), its `lock acquired` log line. The event gap (old owner's last event → that `OwnerChanged`) is also recorded, but it overstates the outage: an owner writes one event per check, so the gap includes time it was still alive and quiet.

The scripts reach the controller API and Prometheus through `kubectl proxy` (the API server's service proxy), not port-forwards: a port-forward is tied to one pod and dies when the failover test deletes it.

## Continuous integration

`.github/workflows/ci.yml` runs on every push to `main` and every pull request, as two parallel jobs on GitHub-hosted Ubuntu runners:

| Job | Steps |
| --- | --- |
| Lint, test and build | `make lint` (golangci-lint, pinned in the Makefile and run with `go run`, so CI and laptops use the same version and config), `make test` (race detector; the MongoDB and Redis integration tests run in Docker on the runner), `make build` (all packages and images) |
| End-to-end on kind | Pinned kind and kubectl; `make kind-up`, `make deploy`, then `make e2e`: under k6 load, `demo:v2-bad` must end `RolledBack` and `demo:v2` must end `Succeeded` |

The e2e check asserts outcomes, not timings: a shared runner is slower and noisier than a laptop, so a time limit would fail for reasons that aren't bugs. If the e2e job fails, it uploads the pod list, Kubernetes events, controller and k6 logs and every rollout event from MongoDB as an artifact (kept 7 days). Images are built on the runner and loaded into kind; nothing is pushed to a registry.

## REST API

| Method | Path | Does |
| --- | --- | --- |
| POST | `/v1/create-rollout` | Start a rollout: namespace, app, image, steps, analysis settings. 201 with id; 409 if one is active |
| GET | `/v1/rollouts/{id}` | Phase, step, last check |
| GET | `/v1/rollouts?app=demo` | History for an app |
| GET | `/v1/rollouts/{id}/events` | Audit trail |
| POST | `/v1/rollouts/{id}/abort` | Roll back now. 202 from Pending, Progressing, Analyzing or Promoting; 409 otherwise |
| POST | `/v1/rollouts/{id}/promote` | Skip the remaining steps and promote (manual override). 202 from Progressing or Analyzing; 409 otherwise (including Pending, before the stable image is recorded) |
| GET | `/healthz`, `/readyz`, `/metrics` | Probes and Prometheus metrics |

Example request:

```json
POST /v1/create-rollout
{
  "namespace": "default",
  "app": "demo",
  "image": "demo:v2-bad",
  "steps": [10, 50, 100],
  "analysis": { "interval": "20s", "checksPerStep": 3, "maxErrorRate": 0.02 }
}
```

Creating uses its own path, `POST /v1/create-rollout`; everything else lives under `/v1/rollouts`, and the 201 response's `Location` header points to `/v1/rollouts/{id}`. `POST /v1/rollouts` returns 405.

Fields left out of `analysis` take the starting values above. Use Go's standard `net/http` router (method and path patterns, Go 1.22+); no web framework.

**Validation** (400 with per-field messages):

- `namespace`, `app`: Kubernetes names (lowercase letters, digits, `-`; at most 63 characters).
- `image`: required, no whitespace.
- `steps`: 1 to 10 weights, each a multiple of 10 (one pod out of 10) between 10 and 100, strictly increasing. The last step need not be 100; the rollout promotes after it.
- `analysis`: `interval` ≥ 5 s (the scrape interval), `checksPerStep` and `failureLimit` ≥ 1, `maxErrorRate` and `errorMargin` in 0–1, `maxP99Ms` > 0, `latencyFactor` ≥ 1, `minRequests` ≥ 0, `maxWait` ≥ `interval`.
- Unknown JSON fields are rejected, so a typo is an error rather than a silently ignored setting. Bodies must be `application/json` (415 otherwise) and at most 1 MB (413).

**Errors** are always `{"error": "...", "fields": {"steps": "..."}}`, with `fields` present only for validation errors.

`stableImage` is empty when a rollout is created; the rollout engine (Phase 4) reads the current stable image from the cluster when the rollout starts. Durations are JSON strings (`"20s"`) in the API and nanoseconds in MongoDB.

Every response carries `X-Request-ID` (the caller's, if valid, else a generated one), and every log line for that request includes it as `request_id`.

## Demo app

| Env var | Meaning | Default |
| --- | --- | --- |
| `VERSION` | Reported in responses | build arg |
| `TRACK` | `stable` or `canary`; metric label | set by the Deployment |
| `ERROR_RATE` | Fraction of `GET /` requests answered with 500 (0 to 1) | build arg, 0 |
| `EXTRA_LATENCY_MS` | Delay added to every `GET /` request | build arg, 0 |

Injection and the `http_*` metrics cover `GET /` only. `/healthz` and `/metrics` stay fast and healthy, so a bad image still becomes ready and probe traffic does not dilute the measured error rate.

Images: `demo:v1`, `demo:v2`, `demo:v2-bad` (20% errors), `demo:v2-slow` (+800 ms). The controller only swaps images; the bad behaviour is baked into the image.
