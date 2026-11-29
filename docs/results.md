# Results

Measured in Phase 8 on the local kind cluster. Every number is the median of 5 runs unless stated. The `interval` column in `docs/results.csv` says which analysis interval a run used. Raw runs go in `docs/results.csv`.

## Test setup

- **Cluster:** kind, 1 control-plane + 2 workers, on an Apple M5 laptop (10 CPUs, 16 GB; Docker Desktop given 10 CPUs and 8 GB)
- **Load:** k6 at 100 RPS, new connection per request, started 30 s before each rollout
- **Analysis settings:** interval 20 s, checksPerStep 3, failureLimit 1, maxErrorRate 0.02, maxP99Ms 500 (the design defaults, untuned)
- **Steps:** 10%, 50%, 100% of 10 pods
- **Prometheus scrape interval:** 5 s
- **How to reproduce:** `make experiment IMAGE=demo:v2-bad RPS=100` (or `demo:v2-slow`, `demo:v2`) and `make failover`

## Results

| Metric | How it's measured | Local (kind) |
| --- | --- | --- |
| Detection time, bad release (`demo:v2-bad`) | Canary ready at step 1 → rollback decision, from events | 20.0 s (range 20.0–22.1) |
| Detection time, slow release (`demo:v2-slow`) | Same, for the slow image | 20.1 s (range 20.0–22.0) |
| Bad rollout, created → rolled back | Created → RolledBack event | 36.9 s |
| Requests served by a bad canary | All canary requests (by `rollout_id`) until it reached 0 pods, from Prometheus | 276, of which 55 were 5xx |
| Failed requests from a bad canary | Canary 5xx ÷ all requests from Created to RolledBack (duration × 100 RPS) | 1.5% |
| k6 failed rate, bad rollout | k6 failed ÷ total for the whole run (30 s warm-up + rollout + 5 s) | 0.76% |
| Failover gap | Old owner's last event → new owner's first event | 17.1 s |
| Takeover time, graceful delete | Owner pod deleted → `OwnerChanged` event | 5.8 s (range 5.5–6.0) |
| Takeover time, force delete | Same, with `--force --grace-period=0` (no preStop; the lock is still released) | 2.3 s (range 1.6–2.7) |
| Takeover time, crash (SIGKILL) | Process killed → lock taken again (`OwnerChanged`, or the `lock acquired` log when the same pod restarts and wins it) | 12.3 s (range 10.4–14.9) |
| Failed requests during failover | k6 failed ÷ total during a rollout with the owner deleted, force-deleted or killed | 0 in all 15 runs |
| Failed requests in a healthy rollout | k6 failed ÷ total during a `demo:v2` rollout | 0 of 25,966 |
| Healthy rollout duration | Created → Succeeded | 224.3 s (with failover: 219.5 s) |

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
| `interval` | 20 s | 10 s | bad: 20.0 → 10.0 s; slow: 20.1 → 10.0 s | 0 of 5 → 0 of 5 |

Everything else as in the test setup; 5 runs of each image at each setting. In more detail (medians):

| | 20 s | 10 s |
| --- | --- | --- |
| `demo:v2-bad`: canary ready → rollback decision | 20.0 s | 10.0 s |
| `demo:v2-bad`: created → rolled back | 36.9 s | 27.3 s |
| `demo:v2-bad`: canary requests / 5xx | 276 / 55 | 177 / 35 |
| `demo:v2-bad`: share of requests failed in that window | 1.5% | 1.3% |
| `demo:v2-slow`: canary ready → rollback decision | 20.1 s | 10.0 s |
| `demo:v2`: created → succeeded | 224.3 s | 132.2 s |
| `demo:v2`: failed requests | 0 | 0 |

Halving the interval halved detection and cut about 36% of the errors a bad release served, and a healthy rollout finished 41% sooner, with no false rollbacks. The cost: each step's evidence is 30 s instead of 60 s (3 checks), so a release that misbehaves only under sustained or bursty load has less time to show it. These test images fail constantly; a release that fails 1 request in 100 would sit much closer to the thresholds, and that's where a longer window earns its keep. A middle ground for real services: keep `interval` short and raise `checksPerStep`, which keeps detection fast but asks for more evidence before moving on.

## Notes

- All 20 runs (5 each of `demo:v2-bad`, `demo:v2-slow`, `demo:v2` and failover) completed; none were excluded.
- Failover runs stop the owning controller 10 s into step 2's analysis, in one of three ways (`MODE=` in `scripts/failover.sh`): `graceful` (`kubectl delete pod`), `force` (`--force --grace-period=0`) and `kill` (SIGKILL to the process on its node, through `crictl`). A force delete is not a crash: it skips the preStop pause but the process still gets SIGTERM and releases its lock, which is why it's the fastest. Only `kill` leaves the lock to expire.
- In 3 of the 5 kill runs the same pod restarted and won its lock back itself; then there is no `OwnerChanged` event, and the takeover time comes from that pod's `lock acquired` log line.
- 4 kill runs were thrown away and rerun: the laptop went to sleep in the middle of them, which froze the whole cluster for 10 minutes at a time. The power log ("Clamshell Sleep") confirmed it; the valid runs don't overlap any sleep.
- Canary request counts come from the raw counter of each canary pod (`max_over_time`, selected by the rollout's `rollout_id`). Up to the last 5 s scrape before a pod stopped can be missed.
- "Failed requests from a bad canary" uses the nominal 100 RPS for the denominator. k6 kept to its rate in every run (about 7,200–7,400 requests for each bad run's roughly 72 s).
