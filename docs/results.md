# Results

Filled in during Phase 8 (local) and Phase 9 (GKE). Every number is the median of 5 runs unless stated. Raw runs go in `docs/results.csv`.

## Test setup

- **Cluster:** kind, 1 control-plane + 2 workers, on an Apple M5 laptop (10 CPUs, 16 GB; Docker Desktop given 10 CPUs and 8 GB)
- **Load:** k6 at 100 RPS, new connection per request, started 30 s before each rollout
- **Analysis settings:** interval 20 s, checksPerStep 3, failureLimit 1, maxErrorRate 0.02, maxP99Ms 500 (the design defaults, untuned)
- **Steps:** 10%, 50%, 100% of 10 pods
- **Prometheus scrape interval:** 5 s
- **How to reproduce:** `make experiment IMAGE=demo:v2-bad RPS=100` (or `demo:v2-slow`, `demo:v2`) and `make failover`

## Results

| Metric | How it's measured | Local (kind) | GKE |
| --- | --- | --- | --- |
| Detection time, bad release (`demo:v2-bad`) | Canary ready at step 1 → rollback decision, from events | 20.0 s (range 20.0–22.1) | |
| Detection time, slow release (`demo:v2-slow`) | Same, for the slow image | 20.1 s (range 20.0–22.0) | |
| Bad rollout, created → rolled back | Created → RolledBack event | 36.9 s | |
| Requests served by a bad canary | All canary requests (by `rollout_id`) until it reached 0 pods, from Prometheus | 276, of which 55 were 5xx | |
| Failed requests from a bad canary | Canary 5xx ÷ all requests from Created to RolledBack (duration × 100 RPS) | 1.5% | |
| k6 failed rate, bad rollout | k6 failed ÷ total for the whole run (30 s warm-up + rollout + 5 s) | 0.76% | |
| Failover gap | Old owner's last event → new owner's first event | 17.1 s | |
| Takeover time | Owner pod deleted → `OwnerChanged` event | 5.8 s (range 5.5–6.0) | |
| Failed requests during failover | k6 failed ÷ total during a rollout with the owner deleted | 0 of 25,558 | |
| Failed requests in a healthy rollout | k6 failed ÷ total during a `demo:v2` rollout | 0 of 25,966 | |
| Healthy rollout duration | Created → Succeeded | 224.3 s (with failover: 219.5 s) | |

## What the numbers say

- **Detection is one check interval.** Every bad and slow release failed its first check, which runs one `interval` (20 s) after step 1 is ready. The 22 s runs are the 2 s reconcile tick landing just after the check was due. The interval is the lever for faster detection.
- **The error check and the latency check are equally fast.** `demo:v2-bad` showed an 18–22% canary error rate and `demo:v2-slow` a canary p99 of 995 ms against stable's 5 ms. Both are far over their thresholds, so neither needed more than one check.
- **A slow release causes no failed requests,** just slow ones. k6 saw 0 failures for `demo:v2-slow`; about 275 requests took about 1 s each before the rollback.
- **The blast radius is small and bounded.** A bad canary takes 10% of traffic for about 30 s (20 s to the check, plus about 6 s to scale back). That's about 55 errors at 100 RPS, about 1.5% of the requests in that window.
- **Failover doesn't hurt users or slow the rollout.** The other replica took over in about 6 s after a graceful delete, with 0 failed requests. The rollout finished in the same time as one without a failover, because the takeover happened during a step's analysis wait.
- **The event gap overstates the outage.** The old owner writes one event per check (every 20 s), so the 17 s gap includes about 11 s in which it was still alive and simply quiet. The takeover time is the real number.
- **A healthy rollout takes about 3.7 min:** 3 steps × (3 checks × 20 s) plus pod start-up and promotion.

## Tuning experiment

Change one setting, rerun, and record the effect.

| Setting changed | Before | After | Detection time before → after | False rollbacks before → after |
| --- | --- | --- | --- | --- |
| | | | | |

## Notes

- All 20 runs (5 each of `demo:v2-bad`, `demo:v2-slow`, `demo:v2` and failover) completed; none were excluded.
- Failover runs deleted the owning pod gracefully (`kubectl delete pod`), 10 s into step 2's analysis. `FORCE=1 make failover` kills it without a grace period instead; that wasn't part of this batch.
- Canary request counts come from the raw counter of each canary pod (`max_over_time`, selected by the rollout's `rollout_id`). Up to the last 5 s scrape before a pod stopped can be missed.
- "Failed requests from a bad canary" uses the nominal 100 RPS for the denominator. k6 kept to its rate in every run (about 7,200–7,400 requests for each bad run's roughly 72 s).
