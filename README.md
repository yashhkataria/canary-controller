# canary-controller

[![CI](https://github.com/yashhkataria/canary-controller/actions/workflows/ci.yml/badge.svg)](https://github.com/yashhkataria/canary-controller/actions/workflows/ci.yml)

A canary deployment controller for Kubernetes, written in Go. It moves traffic to a new version in steps (10% → 50% → 100%), compares the new version's error rate and p99 latency with the current one's in Prometheus, and promotes or rolls back on its own. Two controller replicas share the work through Redis locks, so a crash doesn't stop a rollout.

**Measured on a local kind cluster at 100 requests/s** (medians of 5 runs, [docs/results.md](docs/results.md)):

- A failing or slow release is rolled back **20 s** after the canary is ready, with about **1.5%** of requests in that window failed.
- A healthy release is promoted in **3.7 min** with **0** failed requests out of about 26,000.
- If the controller replica driving a rollout is deleted, the other takes over in **5.8 s**, with **0** failed requests.

![Grafana dashboard during a bad rollout: the canary takes 10% of traffic, its error rate is about 20%, one check fails and the canary weight drops back to 0](docs/img/grafana-bad-rollout.png)

*A bad release (`demo:v2-bad`) on the dashboard: the canary gets 10% of traffic, answers about 20% of it with errors, fails its first check, and is scaled back to 0 within 40 s.*

## How it works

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

1. You start a rollout through the REST API: which app, which new image, which steps.
2. Two Deployments, `demo-stable` and `demo-canary`, sit behind one Service. The controller sets the traffic split by changing their pod counts: 1 canary and 9 stable pods is 10%.
3. At each step, every 20 s, it asks Prometheus for both versions' error rate, p99 latency and request count, and decides: pass, fail, or not enough data. Three passes in a row move to the next step; one failure rolls back.
4. After the last step it promotes: `demo-stable` gets the new image on all 10 pods and the canary goes back to 0.
5. Every decision is stored in MongoDB as an event, so each rollout has a full audit trail.

## Design highlights

The decisions worth knowing about; the reasoning behind each is in [docs/design.md](docs/design.md).

- **Replica ratios, no service mesh.** Traffic follows pod counts. Coarse (10% steps), but nothing to install.
- **Level-triggered reconcile.** Every 2 s the engine compares what a rollout should look like with what the cluster has, and takes one step toward it. A restarted controller just looks again; nothing has to be replayed.
- **Capacity-safe ordering.** It grows the side that gains traffic first and shrinks the other only once the new pods are ready, so capacity never dips.
- **Canary vs stable, not fixed numbers alone.** A canary fails only if it's over a threshold *and* clearly worse than stable. If both are unhealthy, the problem is shared, so it neither promotes nor blames the canary.
- **One owner per rollout, fenced.** A Redis lock per rollout picks which replica drives it. MongoDB writes check a version number, and Kubernetes patches carry the Deployment's `resourceVersion`, so a replica that paused and lost its lock can't overwrite newer work.
- **Observable by default.** Controller metrics, a Grafana dashboard and alert rules ship with the cluster, and every alert links to its section of the [runbook](docs/runbook.md).

## Quickstart

You need Go, Docker (with at least 6 GB of memory), kind, kubectl, Helm and k6; [docs/setup.md](docs/setup.md) has install commands. Then:

```bash
make tools
```

```bash
make kind-up
```

```bash
make deploy
```

`make kind-up` builds the images and creates a 3-node kind cluster called `canary`. `make deploy` installs Prometheus, Grafana, Alertmanager, MongoDB, Redis, the demo app (10 stable pods) and 2 controller replicas; the first run takes 5–10 minutes.

Open the controller API in a terminal and leave it running:

```bash
make controller
```

In a second terminal, start steady load and wait about a minute, so Prometheus has data for both versions:

```bash
make load RATE=100 DURATION=30m
```

Roll out a broken version, which answers 20% of requests with errors:

```bash
curl -s -X POST localhost:8081/v1/create-rollout -H 'Content-Type: application/json' \
  -d '{"namespace":"default","app":"demo","image":"demo:v2-bad","steps":[10,50,100]}'
```

Watch it: one canary pod starts, the first check fails about 20 s later, and the controller scales the canary back to 0.

```bash
kubectl get deploy -l app=demo -w
```

Read what it decided and why, using the `id` from the create response:

```bash
curl -s localhost:8081/v1/rollouts/<id>/events
```

Then try `demo:v2` (healthy; promoted in about 4 minutes) and `demo:v2-slow` (adds 800 ms; rolled back on its p99). Only one rollout per app can be active at a time. When you're done:

```bash
make reset
```

```bash
make load-stop
```

`make kind-down` deletes the cluster.

## Using it

### The REST API

| Method | Path | Does |
| --- | --- | --- |
| POST | `/v1/create-rollout` | Start a rollout. 201 with its id; 409 if the app already has an active one |
| GET | `/v1/rollouts/{id}` | Phase, current step, last check and its numbers |
| GET | `/v1/rollouts?namespace=default&app=demo` | Rollout history for an app |
| GET | `/v1/rollouts/{id}/events` | Audit trail: every check, phase change and owner change |
| POST | `/v1/rollouts/{id}/abort` | Roll back now (202, or 409 if the phase doesn't allow it) |
| POST | `/v1/rollouts/{id}/promote` | Skip the remaining steps and promote (202 or 409) |

The create body takes `namespace`, `app`, `image`, `steps` and an optional `analysis` object. Its fields (`interval`, `checksPerStep`, `failureLimit`, `maxErrorRate`, `errorMargin`, `maxP99Ms`, `latencyFactor`, `minRequests`, `maxWait`) default to the values in [docs/design.md](docs/design.md#analysis-rules).

A rollout's `owner` field and its `OwnerChanged` events show which of the 2 controller replicas is driving it. If the owner stops, the other takes over: at once after a clean shutdown, within `LOCK_TTL` (15 s) after a crash.

### Grafana

```bash
make grafana
```

Open http://localhost:3000/d/canary-rollouts (no login locally). The dashboard shows requests, error rate and p99 by version, the canary's traffic share over time, rollout outcomes and lock activity. It's deployed from `deploy/monitoring/dashboards/canary-rollouts.json`; edit it there, not in Grafana's UI. `make prometheus` and `make alertmanager` open those UIs on ports 9090 and 9093.

Grafana's `admin` password, if you need it:

```bash
kubectl --context kind-canary -n monitoring get secret monitoring-grafana -o jsonpath='{.data.admin-password}' | base64 -d
```

### Email alerts (optional)

Alerts (`CanaryRolledBack`, `CanaryControllerDown`, `CanaryLockLosses` and the demo app's own) show up in Prometheus and Alertmanager. To also get them by email through Gmail's SMTP server, without your address or password ever going into the repo:

1. In your Google account, turn on 2-Step Verification, then create an **App Password** (Security → App passwords).
2. Store it as a Kubernetes Secret. This reads it without echoing it or saving it in your shell history:

   ```bash
   read -s APP_PW && kubectl -n monitoring create secret generic alertmanager-smtp --from-literal=password="$APP_PW" && unset APP_PW
   ```

3. Create your local settings file (git-ignored) and replace `YOUR_GMAIL_ADDRESS` (the sender) and `YOUR_EMAIL_ADDRESS` (the recipient):

   ```bash
   cp deploy/monitoring/values.local.example.yaml deploy/monitoring/values.local.yaml
   ```

4. Apply it with `make deploy`. Emails are only sent while the cluster is running.

When an alert arrives, follow [docs/runbook.md](docs/runbook.md).

### Measuring rollouts

Each command resets the demo app, runs k6, does one rollout, prints what it measured and appends a row to `docs/results.csv`:

```bash
make experiment IMAGE=demo:v2-bad RPS=100
```

```bash
make failover
```

`make reset` only puts the demo app back: stable on `demo:v1` with 10 pods, canary at 0. How each number is measured is in [docs/design.md](docs/design.md#experiments).

## Results

| What | Median of 5 runs |
| --- | --- |
| Bad release (20% errors): canary ready → rollback decision | 20.0 s |
| Slow release (+800 ms): canary ready → rollback decision | 20.1 s |
| Requests failed while a bad canary was live | 1.5% (55 of about 3,700) |
| Healthy release: created → promoted | 224 s, 0 failed requests |
| Controller owner deleted → other replica takes over | 5.8 s, 0 failed requests |
| Controller owner crashes (SIGKILL) → lock taken again | 12.3 s, 0 failed requests |
| Same bad release with a 10 s check interval | detected in 10.0 s; healthy rollouts 132 s, 0 false rollbacks |

Detection takes one check interval because the first check already fails, so the interval is the lever: halving it halved detection with no false rollbacks here, at the cost of judging each step on 30 s of evidence instead of 60 s. Full tables and notes: [docs/results.md](docs/results.md).

What happens in every failure case (bad image, no traffic, Prometheus, MongoDB or Redis down, controller crash, manual edits, API errors), how to tell from the outside and how to debug it: [docs/scenarios.md](docs/scenarios.md).

## Development

```bash
make test       # all tests with the race detector; MongoDB and Redis integration tests need Docker
make test-unit  # unit tests only
make lint       # golangci-lint: formatting and static checks (.golangci.yml)
make build      # compile everything and build all Docker images
make e2e        # on a running cluster: demo:v2-bad must roll back and demo:v2 must succeed
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs on every push to `main` and every pull request. One job runs lint, tests and build. The other creates a kind cluster on the GitHub runner, runs `make deploy` and `make e2e`, and uploads the controller logs, pod list and rollout events if it fails.

Every `make` target is listed by `make help`.

| Path | What's there |
| --- | --- |
| `cmd/controller`, `cmd/demo-app` | the two programs (`main` only) |
| `internal/api` | REST handlers, validation, request logging |
| `internal/rollout` | the rollout engine: reconcile loop, checks, ownership |
| `internal/analysis` | Prometheus queries and the pass/fail/inconclusive decision |
| `internal/k8s` | scaling and image changes through client-go |
| `internal/store`, `internal/lock` | MongoDB repository, Redis locks |
| `internal/metrics`, `internal/logging` | the controller's own metrics; the logger carried in `context.Context` |
| `internal/demoapp` | the demo app, with error and latency injection |
| `deploy/` | kind config, Kubernetes manifests, monitoring values and dashboard |
| `scripts/`, `loadtest/` | experiment and e2e scripts; the k6 script |
| `docs/` | design, setup, runbook, scenarios and debugging, results, build notes |

## Configuration

### Controller (`cmd/controller`)

| Env var | Meaning | Default |
| --- | --- | --- |
| `PORT` | HTTP port | `8080` |
| `MONGO_URI` | MongoDB connection string | `mongodb://mongodb.canary-system:27017` |
| `MONGO_DATABASE` | Database for `rollouts` and `events` | `canary` |
| `PROMETHEUS_URL` | Prometheus base URL for analysis queries | `http://monitoring-kube-prometheus-prometheus.monitoring:9090` |
| `REDIS_ADDR` | Redis `host:port` for per-rollout locks | `redis.canary-system:6379` |
| `LOCK_TTL` | How long a rollout lock lives without renewal (3s to 5m); renewed every third of it | `15s` |
| `ENGINE_INTERVAL` | How often the engine scans active rollouts (500ms to 1m) | `2s` |
| `KUBECONFIG` | Kubeconfig to use when not running in a cluster | in-cluster config, then `~/.kube/config` |
| `POD_NAME` | This replica's name, stored as a rollout's `owner` | the Deployment sets it; falls back to `HOSTNAME` |
| `LOG_LEVEL` | `debug`, `info`, `warn` or `error` | `info` |

Invalid values stop the controller at startup. Probe requests (`/healthz`, `/readyz`, `/metrics`) are logged at `debug`.

### Demo app (`cmd/demo-app`)

Listens on `:8080` and serves `GET /` (JSON with version and track), `GET /healthz` and `GET /metrics`. Error and latency injection apply to `GET /` only, so probes stay healthy.

| Env var | Meaning | Default |
| --- | --- | --- |
| `VERSION` | Reported in responses | image build arg, else `dev` |
| `TRACK` | `stable` or `canary`; the `track` metric label | `unknown` (set it in the Deployment) |
| `ERROR_RATE` | Fraction of `GET /` requests answered with 500, 0 to 1 | image build arg, else `0` |
| `EXTRA_LATENCY_MS` | Delay in ms added to every `GET /` request | image build arg, else `0` |

Metrics: `http_requests_total{track, code}` and `http_request_duration_seconds{track}` (histogram), counting `GET /` only.

### Local environment (`make` variables)

| Variable | Meaning | Default |
| --- | --- | --- |
| `RATE` | Requests per second `make load` sends to the demo Service | `50` |
| `DURATION` | How long `make load` runs | `10m` |
| `IMAGE` | Image `make experiment` rolls out | `demo:v2` |
| `RPS` | Requests per second for `make experiment`, `make failover` and `make e2e` | `100` |
| `CLUSTER` | kind cluster name | `canary` |
| `KUBE_CONTEXT` | kubectl/Helm context every target uses | `kind-$(CLUSTER)` |

### Experiment scripts (`scripts/`)

| Env var | Meaning | Default |
| --- | --- | --- |
| `WARMUP` | Seconds of load before the rollout starts | `30` |
| `INTERVAL` | Analysis `interval` for the rollouts the scripts start (recorded in the CSV's `interval` column) | `20s` |
| `ROLLOUT_TIMEOUT` | Seconds to wait for a rollout to finish before giving up | `1200` |
| `MID_STEP` | `failover.sh`: seconds into step 2 before deleting the owner pod | `10` |
| `MODE` | `failover.sh`: `graceful` deletes the owner pod, `force` deletes it with no grace period, `kill` sends SIGKILL to the process (a real crash) | `graceful` |
| `PROXY_PORT` | Local port for `kubectl proxy` | `18001` |
| `CSV` | File runs are appended to (`make e2e` uses a temporary file) | `docs/results.csv` |

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| Grafana or Prometheus pods restart (`OOMKilled`) | Docker has too little memory. Give it at least 6 GB (Docker Desktop → Settings → Resources) |
| `curl localhost:8081` refused after it worked | The `make controller` port-forward stopped (it ends when its pod restarts). Run it again |
| Create returns 409 | That app already has an active rollout. Wait for it to finish, or abort it |
| A rollout ends with "inconclusive … canary served N requests" | Too little traffic to judge. Start `make load` and wait a minute before creating the rollout |
| Pods stuck in `ErrImagePull` or `ImagePullBackOff` | The image isn't in the kind cluster. `make kind-up` builds and loads all images again |
| kubectl talks to the wrong cluster | Every `make` target uses `--context kind-canary`; for your own commands run `kubectl config use-context kind-canary` |

## Project status

Complete. It was built in 9 phases: demo app, local cluster, API and store, rollout engine, analysis and rollback, high availability, observability, measurement, and CI with this README. Each phase is tagged (`phase-0` … `phase-9`), and [docs/notes.md](docs/notes.md) records what was built in each, the key decision, the trade-off, what broke and how it was fixed.

## License

MIT, see [LICENSE](LICENSE).
