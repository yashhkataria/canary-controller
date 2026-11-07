# Build notes

One entry per phase, written in your own words after the phase is done. These become your interview answers, so write them as if explaining to an interviewer.

## Template

Copy this block for each phase:

```markdown
### Phase N: <name> (<date>)

- **What I built:**
- **Key decision and why:**
- **Trade-off I accepted:**
- **Something that broke and how I fixed it:**
- **Interview question I can now answer:**
- **Numbers recorded (if any):**
```

## Entries

### Phase 0: Project setup (2026-10-17)

- **What I built:** repo layout, CLAUDE.md, design doc, setup guide, tool check script.
- **Key decision and why:** keep the design in `docs/design.md` so every Claude Code session works from the same decisions.
- **Trade-off I accepted:** deciding the architecture before writing code means some decisions turn out incomplete once real traffic hits them, and they have to be revised. That happened several times: abort and promote semantics (Phase 4), canary queries that needed a per-rollout label (Phase 5), and Kubernetes-side fencing (Phase 6). I accepted that cost in exchange for a fixed reference, with one rule: ask before deviating, and update the design doc in the same change.
- **Something that broke and how I fixed it:** the layout said empty folders hold a `.gitkeep`, but none existed. Git doesn't track empty directories, so the planned folders were only on my disk, and a stray `workflows/` folder at the repo root duplicated `.github/workflows`. Removed the stray folder in Phase 1, and each folder got real files as its phase filled it.
- **Interview question I can now answer:** "How do you keep a project consistent when the work is spread over many sessions, or many people?" One written source of truth (the design doc plus project instructions with conventions), decisions changed only on purpose and recorded where they're made, and a phase gate so every phase ends with tests, docs, notes, a commit and a tag.
- **Numbers recorded (if any):** none; the first measurements came in Phase 1.

### Phase 1: Demo app (2026-10-17)

- **What I built:** a small Go web server (`GET /`, `/healthz`, `/metrics`) whose behaviour is set by env vars: `ERROR_RATE` fails that share of requests with 500, `EXTRA_LATENCY_MS` delays every request. It records `http_requests_total{track, code}` and the histogram `http_request_duration_seconds{track}`, shuts down gracefully on SIGTERM, and ships as a distroless, non-root image. One Dockerfile builds four images through build args: `demo:v1`, `demo:v2`, `demo:v2-bad` (20% errors) and `demo:v2-slow` (+800 ms).
- **Key decision and why:** error and latency injection apply to `GET /` only. If `/healthz` failed 20% of the time, Kubernetes would mark the bad pods unready and they would never get traffic to be judged on; and probe traffic counted in the metrics would dilute the error rate the controller measures.
- **Trade-off I accepted:** the bad behaviour is baked into the image, not switchable at runtime. That matches real life (a bad release is a bad image, and the controller only swaps images), but it means four images to build and load.
- **Something that broke and how I fixed it:** `~/go` was owned by root, so Go couldn't download modules; fixed with `chown`. The random error injection made tests flaky in principle, so the handler takes the random function as a parameter and tests pass a stepped sequence that makes exactly 2 of every 10 requests fail.
- **Interview question I can now answer:** "Why inject the source of randomness instead of calling `rand` directly?" Dependency injection makes the behaviour deterministic in tests (exactly 20 of 100 fail at rate 0.2), while production uses a concurrency-safe random source.
- **Numbers recorded (if any):** image about 18 MB. `demo:v2-bad` failed 204 of 1,000 requests (20.4%). `demo:v2-slow` answered `GET /` in 0.81 s while `/healthz` took 0.002 s.

### Phase 2: Local cluster, monitoring and load (2026-10-18)

- **What I built:** a kind cluster (1 control plane, 2 workers, Kubernetes 1.37 pinned by digest); kube-prometheus-stack with 5 s scrapes, Alertmanager and demo alert rules; `demo-stable` (10 pods) and `demo-canary` (0 pods) behind one Service, scraped by a PodMonitor; MongoDB and Redis StatefulSets in `canary-system`; and a k6 Job sending a constant request rate with `noConnectionReuse`. Every make target names its kubectl context so it can't touch another cluster.
- **Key decision and why:** traffic splitting by replica ratio. Both Deployments carry `app=demo` and one Service selects only `app`, so traffic share is roughly pod share. No service mesh to install; the cost is coarse steps (10%) and per-connection balancing.
- **Trade-off I accepted:** no CPU limits on the demo pods (throttling would add latency the controller would read as a slow canary), and Alertmanager with no notification receiver yet (alerts are visible but not sent).
- **Something that broke and how I fixed it:** Grafana was OOM-killed at a 256 MB limit (raised to 512 MB). Pods refused to start because `runAsNonRoot` can't verify a non-numeric user (`nonroot`), so the image and manifests use UID 65532. A clock alert fired forever on kind nodes (turned off). And a deploy was reported as successful because `cmd | tail` returned `tail`'s exit code; checks now use `pipefail`.
- **Interview question I can now answer:** "Why does a pod need a preStop sleep if the app already shuts down gracefully?" Deleting a pod sends SIGTERM and removes it from routing at the same time, and routing takes a moment to reach every node. Without the pause the app closes while some nodes still send it traffic.
- **Numbers recorded (if any):** pod-kill test under 50 req/s with 4 pods deleted: 0 of 12,000 requests failed with the 5 s preStop sleep, 16 of 12,000 without it (15 timeouts, 1 refused), and Prometheus counted none of those 16. One canary pod on `v2-bad` showed 21% errors against stable's 0%, and the alert fired in about 85 s. `v2-slow` showed p99 about 1 s (the true 0.8 s, read through coarse histogram buckets) against 5 ms.

### Phase 3: Controller API and MongoDB store (2026-10-18)

- **What I built:** the controller's REST API on `net/http` (`POST /v1/create-rollout`, get, list, events, health, readiness, metrics) with strict JSON validation, per-field errors, request IDs, structured request logs and panic recovery; and a MongoDB store with a unique partial index and version-checked updates. Integration tests run against a real MongoDB through testcontainers.
- **Key decision and why:** let the database enforce the rules that matter. A unique partial index on `{namespace, app}` where `active: true` makes "one active rollout per app" impossible to race, and every update filters on `{_id, version}` and increments `version`, so a stale writer matches nothing (the fencing token used again in Phase 6).
- **Trade-off I accepted:** creating a rollout and writing its `Created` event are two writes, not one transaction, because transactions need a MongoDB replica set and ours is a single node.
- **Something that broke and how I fixed it:** during testing the MongoDB StatefulSet had been scaled to 4 pods. They were 4 unconnected standalone databases behind one Service, so writes landed on random pods and a smoke-test rollout seemed to vanish. Found it by checking the Service's endpoints, scaled back to 1, and learned that more pods is not more database: that needs a replica set.
- **Interview question I can now answer:** "How do you stop two writers from overwriting each other without locks?" Optimistic concurrency: every write says "only if the version is still N" and bumps it; the loser's write matches nothing and it re-reads.
- **Numbers recorded (if any):** 11 store integration tests and 72 API test cases. With MongoDB stopped, the controller went unready within 10 s with 0 restarts (readiness checks MongoDB, liveness doesn't) and was ready again 2 s after MongoDB returned.

### Phase 4: Rollout engine (2026-10-27)

- **What I built:** `internal/k8s` (client-go; merge patches on the `scale` subresource, image patches on the pod template, a strict "ready at N" check), and an engine that scans active rollouts every 2 s and reconciles each one through Pending, Progressing, Analyzing, Promoting and RollingBack. Abort and promote endpoints, and least-privilege RBAC (`get` and `patch` on Deployments and their scale in `default`, nothing else).
- **Key decision and why:** level-triggered reconcile with at most one action per pass. Each pass reads the stored desired state and the real cluster and closes one gap, so repeating it changes nothing and a restarted controller just carries on. Within every step the side that grows goes first and the side that shrinks waits until the other is ready, so capacity never drops below 10 ready pods.
- **Trade-off I accepted:** polling every 2 s instead of client-go informers, which is simpler and plenty at this scale but wastes some API calls; and analysis was a fixed wait until Phase 5.
- **Something that broke and how I fixed it:** while a controller pod was being replaced, the old pod (in its preStop pause) and the new one ran engines at the same time. The MongoDB version check kept the state safe; Phase 6 removed the overlap with locks. To trust the capacity test, I removed the "wait until ready" rule on purpose and checked the test failed.
- **Interview question I can now answer:** "Level-triggered or edge-triggered, and why does it matter for a controller?" Level-triggered compares desired with actual every time, so missed events and crashes don't matter; edge-triggered reacts to each event and breaks if one is missed or replayed.
- **Numbers recorded (if any):** a 3-step rollout took 60 s with fast analysis settings. Abort at 50% rolled back in 6 s, stable to 10 before canary to 0. A missing image rolled back after `maxWait` (30 s) while stable kept 10 ready pods. 0 of 15,001 requests failed through a rollout, an abort and a controller crash.

### Phase 5: Automated analysis and rollback (2026-10-31)

- **What I built:** `internal/analysis`, a Prometheus client running error-rate, p99 and request-count queries for both tracks, and a pure `decide()` applying five ordered rules. The engine checks every `interval` once a step is ready: passes must come in a row, failures count per step, inconclusive past `maxWait` rolls back, and every check is stored as `lastCheck` and a `Check` event.
- **Key decision and why:** judge the canary against stable, not only against fixed limits. If stable is unhealthy too, the problem is shared (a database outage, say), so the verdict is inconclusive: don't promote, and don't blame the canary. And missing evidence never means pass: no traffic or Prometheus being down ends in a rollback after `maxWait`.
- **Trade-off I accepted:** a canary exposes real users. At 10% with 20% errors, about 2% of requests fail for the 20 to 30 s it takes to detect and roll back. Promotion needs 3 passes in a row (about a minute of evidence per step); rollback needs one failure.
- **Something that broke and how I fixed it:** `v2-slow`, rolled out right after `v2-bad`, was rolled back for 12.9% errors although it never returns errors. Breaking the query down by pod showed the previous `v2-bad` canary pod was still inside the 1-minute window: `track="canary"` names a Deployment, not a version. Fixed by labelling canary pods with the rollout's ID and filtering canary queries on it. Also: a float-rounding test case that didn't actually exercise rounding (`0.2 + 0.1` does), and a load test that ended mid-rollout, which correctly rolled back on missing evidence.
- **Interview question I can now answer:** "Why compare the canary with the stable version rather than only with thresholds?" Absolute thresholds alone would blame a new release for an outage that hits everyone; the comparison separates "the canary is bad" from "everything is bad".
- **Numbers recorded (if any):** `v2-bad` caught at the first check, 19 s after step 1 was ready (canary 20.5% errors against stable 0.0%), rolled back 37 s after the rollout began. `v2-slow` caught on p99 995 ms about 30 s after start. `v2` promoted after 9 passing checks in 3 min 42 s. With stable deliberately broken (about 20% errors), every check was inconclusive and the rollout rolled back after `maxWait`.

### Phase 6: High availability (2026-11-07)

- **What I built:** two controller replicas sharing work through per-rollout Redis locks (`SET NX PX`, Lua renew and release), sticky ownership with an `OwnerChanged` audit event, release on finish and shutdown, lock metrics, a PodDisruptionBudget, and fencing on every system the controller writes to.
- **Key decision and why:** locks for efficiency, fencing tokens for correctness. A lock with a TTL can't stop a replica that froze past its TTL from acting when it wakes; only the system being written to can refuse a stale writer.
- **Trade-off I accepted:** a patch can be refused (409) by an ordinary race, such as the Deployment controller updating status between our read and our patch. That costs one tick (2 s), never correctness.
- **Something that broke and how I fixed it (learning):** the first version fenced MongoDB (the `version` check) but not Kubernetes. A replica frozen in the middle of a reconcile could wake up after another replica took over and still send one stale scale or image patch; Kubernetes accepted it because it knew nothing about our version number or our lock, and for up to 2 s the capacity rule could break. Re-checking the lock before each patch would only narrow the window, because the pause can come right after the check. The fix was to make Kubernetes enforce a fencing token of its own: every patch carries the `resourceVersion` it was based on, and every lock acquisition stamps both Deployments with the new lock value, which changes their `resourceVersion` so the old owner's in-flight patch gets 409. I proved it with a test that freezes replica A between its read and its patch while B takes over: with the stamp, A's patch is refused; with the stamp switched off, it lands. The real API server refuses the same stale patches (checked with `kubectl patch` carrying an old `resourceVersion`). The lesson: fence every system you write to, not only your database.
- **Interview question I can now answer:** "Your lock has a TTL. What happens if the lock holder pauses longer than that?" It wakes believing it still owns the work. The lock can't save you; every system it writes to must reject stale writers. Here MongoDB checks a version, Redis rejects the renewal, and Kubernetes checks `resourceVersion` after the new owner's stamp.
- **Numbers recorded (if any):** takeover after a graceful delete about 7 s (5 s preStop, then release and the next scan); after SIGKILL or a freeze about 15 s (the lock TTL). 0 failed requests out of 36,001 while the owning controller was deleted, killed and frozen during a 10-step rollout.

### Phase 7: Observability (2026-11-08)

- **What I built:** controller metrics (`canary_rollouts_total{result}`, `canary_rollout_duration_seconds`, `canary_analysis_checks_total{verdict}`, `canary_active_rollouts`, `canary_weight_percent{app}`, lock acquisitions and losses) scraped by a PodMonitor; `owner` on every log line and `rollout_id` on every rollout-related one; a Grafana dashboard kept as JSON in the repo and loaded by the Grafana sidecar from a labelled ConfigMap; three alert rules (`CanaryRolledBack`, `CanaryControllerDown`, `CanaryLockLosses`); and email delivery through Gmail SMTP.
- **Key decision and why:** everything as code, secrets nowhere in it. The dashboard and alerts live in the repo, so a fresh cluster gets them from `make deploy`; my email address sits in a git-ignored values file and the SMTP password only in a Kubernetes Secret created by hand. And metrics are honest about two replicas: counters are summed, the active-rollout gauge (which both replicas report) takes the max, and only a rollout's owner reports its canary weight, deleting the series when it lets go.
- **Trade-off I accepted:** anonymous read-only Grafana locally (convenient, not for a shared cluster); emails only while the laptop and cluster are running; the rollout-duration percentiles are estimated from coarse histogram buckets.
- **Something that broke and how I fixed it (learning):** `CanaryRolledBack` did not fire after a real rollback. A labelled counter such as `canary_rollouts_total{result="rolled_back"}` only comes into existence at its first increment, so Prometheus's first sample of it is already 1, and `increase()` sees no change: the first rollback after every controller restart was invisible to the alert and to the dashboard's outcomes panel. Confirmed by reading the raw series (first samples 1, 1, 1; `increase` = 0). Fix: create every known label value at 0 when the controller starts; after that the alert fired 6 s after a rollback. Smaller ones: the canary-weight panel showed "No data" when no rollout was running (fixed with `or vector(0)`), and I had claimed the dashboard's PromQL could be validated with Prometheus's parser at no cost; it lives in a large module, so instead every panel query was run against the real Prometheus.
- **Something else that broke (learning):** after making `CanaryRolledBack` per app, the email said the rollout was in `canary-system`; it was in `default`. Prometheus attaches the scrape target's own `namespace` label (the controller pod's), and when a metric already has a label of that name, it keeps the target's value and renames ours to `exported_namespace`. Renamed our label to `rollout_namespace`, and added a test that fails if any metric uses a label name Prometheus sets itself.
- **On-call:** an alert is only useful if the person who gets it knows what to do. The rollback alert now names the app, links to that app's latest rollout and to the dashboard filtered to it, and every alert links to its section of `docs/runbook.md`. The durable evidence is the rollout's events in MongoDB; logs are short-lived until centralised logging (planned with GKE).
- **Interview question I can now answer:** "Your alert uses `increase()` on a counter and never fired for the first event. Why?" A labelled counter appears with its first increment, so the first scraped value is already 1 and there is no earlier sample to compare it with. Initialise every known label combination at 0 when the process starts.
- **Numbers recorded (if any):** 2 of 2 controller replicas scraped; 0 log lines without `owner`; 10 dashboard panels, every query valid and returning data; `CanaryRolledBack` firing 6 s after a rollback and its email sent 43 s after the rollback (13 s to fire, 30 s Alertmanager grouping); the per-app rollback email sent with the right `default/demo` and working links; 6 emails sent in total during testing, 0 failed.

