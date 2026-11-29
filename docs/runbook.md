# On-call runbook

What to do when an alert email arrives. Each alert links to its section here (`runbook_url`). For every failure case the controller handles, with the exact reason strings and live-tested timings, see [scenarios.md](scenarios.md).

## Before you start

You need two tunnels, each in its own terminal (both stay open):

```bash
make controller
```

```bash
make grafana
```

- Controller API: http://localhost:8081
- Dashboard: http://localhost:3000/d/canary-rollouts/canary-rollouts (no login locally)

### Where the evidence lives, and for how long

| Evidence | How to get it | Kept for |
| --- | --- | --- |
| Rollout record and its events (every check with both tracks' numbers, every phase change, every owner change) | `GET /v1/rollouts/<id>` and `/events` | indefinitely (MongoDB); always start here |
| Dashboard metrics | Grafana | 1 day; screenshot during the incident |
| Kubernetes events (image pulls, crashes, failing probes) | `kubectl get events` | about 1 hour; check early |
| Controller logs (`owner`, `rollout_id` on every line) | `kubectl logs` | until the pod is replaced |
| The rolled-back version's own logs | none | gone once canary pods scale to 0; reproduce with `docker run` until centralised logging exists |

## CanaryRolledBack

The controller judged a new version unhealthy and already undid it. Users should be back on the stable version. Confirm that, find out why, decide what happens next. The email names the app (`namespace/app`).

**1. Are users OK right now?** Open the dashboard for the app, covering the alert's time:

| Check | Healthy after a rollback | If not |
| --- | --- | --- |
| Canary weight | dropped to 0 | rollback stuck: see "Stuck rollback" below |
| Error rate and p99, stable line | flat and normal | stable is unhealthy too: a different incident; escalate to the app or its dependencies |
| Requests per second, total | steady | users lost capacity: escalate |

**2. Find the rollout.**

```bash
curl -s 'localhost:8081/v1/rollouts?namespace=default&app=demo&limit=1'
```

Note `id`, `canaryImage` (the release), `stableImage` (what users are on now), `reason` and `lastCheck`.

**3. Classify the reason.**

| `reason` starts with | Meaning | Usually owned by |
| --- | --- | --- |
| `step N (X%) failed: canary error rate` | the new version returns errors | release developers |
| `step N (X%) failed: canary p99` | the new version is too slow | release developers |
| `… inconclusive … canary served N requests, need M` | not enough traffic to judge; the release may be fine | traffic or load source |
| `… inconclusive … stable is also unhealthy` | everything was unhealthy; the release was not blamed | the app's dependencies |
| `… inconclusive … analysis failed: prometheus` | the controller couldn't measure | monitoring or platform |
| `step N (X%) not ready after` | canary pods never became ready (bad tag, crash on start, failing probe) | release developers or build pipeline |
| `promotion not ready after` | the new version couldn't run as stable at full scale | developers or capacity |
| `aborted by user` | someone pressed abort | ask them |
| `cannot start: … not found` / `forbidden` | a Deployment is missing or RBAC is missing | platform |

**4. Read the timeline.**

```bash
curl -s localhost:8081/v1/rollouts/<id>/events
```

Find the first `Check` that went wrong and its step (10% exposed few users, 50% many more). Sudden failure points to a plain bug; checks getting worse step by step point to a load-related bug. `OwnerChanged` shows whether a controller crash or handover happened during the rollout.

**5. Match it on the dashboard.** Zoom to the rollout's start and end (from the events) and compare canary and stable on error rate and p99. That screenshot is the evidence to hand over.

**6. Logs, while they still exist.**

```bash
kubectl -n canary-system logs -l app=controller --prefix --since=2h | grep <id>
```

```bash
kubectl get events -n default --sort-by=.lastTimestamp | grep demo-canary | tail -20
```

To see the bad version's own errors, run it on its own and send it requests:

```bash
docker run --rm -p 18080:8080 -e TRACK=canary <canaryImage>
```

**7. Decide.**

| Classification | Action |
| --- | --- |
| errors, latency, not ready | block the release; hand developers the image tag, the failing `Check` message and the dashboard screenshot; don't retry until fixed |
| not enough traffic, Prometheus down | fix the cause, then run the same rollout again |
| stable also unhealthy | open an incident for the shared problem; retry after it's fixed |
| controller or permission problem | fix the platform side, then retry |

**8. Close out.** Confirm stable runs `stableImage` on 10 ready pods and no rollout is active:

```bash
kubectl get deploy -l app=demo -o custom-columns=NAME:.metadata.name,READY:.status.readyReplicas,IMAGE:.spec.template.spec.containers[0].image
```

The alert resolves by itself about 5 minutes after the rollback (a `[RESOLVED]` email follows). Record what failed, at which step, for how long users saw errors, and who owns the follow-up.

**Known gap:** a rollout that ends within its first scan (for example `cannot start: … not found`) can finish before Prometheus has seen its outcome counter at 0, so this alert may not fire for it. Those are configuration errors; `GET /v1/rollouts?app=…` still shows them.

### Stuck rollback

If the canary weight isn't 0 after the alert:

```bash
curl -s localhost:8081/v1/rollouts/<id> | grep -o '"phase":"[^"]*"'
```

```bash
kubectl -n canary-system get pods -l app=controller
```

- Controller down: restore it (see CanaryControllerDown); it resumes the rollback from MongoDB.
- Controller up but nothing moves: check Redis and MongoDB. Without Redis the controller deliberately pauses.
- Last resort, by hand, in this order (stable up first, then canary down):

  ```bash
  kubectl scale deployment demo-stable --replicas=10
  ```

  ```bash
  kubectl scale deployment demo-canary --replicas=0
  ```

  Then mark the rollout finished (abort it once the API is back), or the controller undoes your fix when it returns.

## CanaryControllerDown

No controller replica has been healthy for 2 minutes, so nobody is driving rollouts. Rollouts in progress are frozen where they are (no progress, no rollback).

```bash
kubectl -n canary-system get pods -l app=controller
```

```bash
kubectl -n canary-system describe pods -l app=controller | tail -30
```

```bash
kubectl -n canary-system logs -l app=controller --prefix --tail=50
```

Common causes: MongoDB unreachable (pods not ready), a bad controller image, the Deployment scaled to 0, node trouble. When a replica is back, it picks up every active rollout from MongoDB within seconds; check the dashboard's canary weight moves again.

## CanaryLockLosses

Replicas keep losing rollout locks: a replica stopped working on a rollout it held. Losses are safe (fencing rejects stale writes) but frequent ones mean takeovers are churning.

```bash
kubectl -n canary-system logs -l app=controller --prefix --since=30m | grep -E 'lock expired|renewal failed'
```

```bash
kubectl -n canary-system exec redis-0 -- redis-cli ping
```

`renew_error` means Redis is unreachable or slow; `renew_rejected` means a replica paused longer than `LOCK_TTL` (CPU starvation, node pressure) or the TTL is too short. Check the lock panels on the dashboard to see which replica.

## DemoHighErrorRate and DemoHighLatency

The demo app itself is failing or slow on one track (the alert's `track` label). If `track` is `canary`, a rollout is probably running and the controller will roll it back on its own: wait for `CanaryRolledBack`. If `track` is `stable`, users are affected without any rollout to blame: look at the app and its dependencies, and know that any rollout started now will stay inconclusive and not promote.

## DemoStableDegraded

demo-stable has fewer available pods than it should, for 2 minutes. During a rollout this can briefly be expected; otherwise check `kubectl get pods -l app=demo,track=stable` and their events for crashes or scheduling problems.

## DemoTargetDown

Prometheus can't scrape a demo pod. Its metrics are missing, so checks for that track may go inconclusive. Check the pod is running and `/metrics` answers.
