# canary-controller

A Go service that runs canary rollouts on Kubernetes. It shifts traffic in
steps (via replica ratios), checks Prometheus error rate and p99 latency,
and promotes or rolls back automatically. Rollout state lives in MongoDB;
Redis locks give each rollout one owner across controller replicas.
Full design: docs/design.md. Follow it; ask before deviating.

## Stack
Go (stdlib net/http, log/slog), client-go, MongoDB Go driver v2,
go-redis v9, prometheus/client_golang. Local cluster: kind.
Monitoring: kube-prometheus-stack. Load: k6.
Module path: github.com/yashhkataria/canary-controller

## Repo layout
- cmd/controller, cmd/demo-app: main packages only; keep them thin
- internal/api: HTTP handlers
- internal/demoapp: demo app handlers, config and metrics
- internal/logging: logger carried in context.Context (logging.With/From)
- internal/rollout: state machine and reconcile loop
- internal/analysis: Prometheus queries and decide()
- internal/k8s: client-go wrappers (scale, set image)
- internal/store: MongoDB repository
- internal/lock: Redis locks
- internal/metrics: the controller's own Prometheus metrics
- deploy/: kind config, Kubernetes manifests, monitoring values
- loadtest/: k6 scripts; scripts/: experiment runners and tool checks
- docs/: design.md, setup.md, notes.md, results.md, img/
Empty folders hold a .gitkeep; delete it once a folder has real files.

## Conventions
- Propose a plan before writing code; keep each change small.
- context.Context on every call that does I/O; timeouts on all network calls.
- Table-driven tests for pure logic; client-go fake clientset for
  Kubernetes code; testcontainers-go for MongoDB/Redis integration tests.
- No new dependencies without asking.
- Config via env vars, documented in README.
- After each change, explain what you did and why in a few lines.
- Never create cloud resources without asking first.

## Phase gate (mandatory)
A phase is done only when all of these hold, in this order:
1. Tests pass (`make test`) and the phase is verified end to end in kind.
2. docs/design.md, README and the Status section below are updated.
3. docs/notes.md has the phase's entry with every template field filled:
   what was built, key decision, trade-off, what broke and the fix,
   an interview question, and measured numbers.
4. The phase is committed, pushed, and tagged `phase-N`.
Do not propose or start the next phase while the previous phase's
notes.md entry is missing or incomplete; write it first.

## Commands
make help | make tools | make test | make test-unit | make build-demo | make build-controller
make kind-up | make kind-down | make deploy | make controller-reload | make load | make load-stop
make prometheus | make grafana | make alertmanager | make controller
make reset | make experiment | make failover
make lint | make build | make e2e

## Status
Phase 0 done: repo layout, go.mod, CLAUDE.md, docs, tool check (make tools).
Phase 1 done: demo app (internal/demoapp, cmd/demo-app), Dockerfile,
make test, make build-demo.
Phase 2 done: kind cluster, kube-prometheus-stack (Alertmanager on, demo
alert rules), demo Deployments + PodMonitor, MongoDB and Redis in
canary-system, k6 Job (make kind-up | deploy | load).
Phase 3 done: controller REST API (internal/api) with validation and
request logging, MongoDB store (internal/store) with version-fenced updates
and the unique partial index, rollout types (internal/rollout),
testcontainers integration tests, controller image and manifests.
Phase 4 done: internal/k8s (client-go, scale-subresource patches, image
patches, readiness check), rollout engine in internal/rollout (2 s
level-triggered reconcile, capacity-safe ordering, fixed-wait analysis,
maxWait safety net), abort/promote endpoints, least-privilege RBAC.
Phase 5 done: internal/analysis (Prometheus queries scoped by namespace,
app and the canary's rollout-id label; pure decide() with the five rules),
engine checks every interval with pass streaks, per-step failures and
maxWait for inconclusive; lastCheck, stepChecks and Check events.
Phase 6 done: internal/lock (go-redis SET NX PX, Lua renew/release,
replica-id:token values), engine drives only locked rollouts (sticky,
renew every ttl/3, stop at once on loss, release on finish/shutdown,
OwnerChanged events), internal/metrics lock metrics, 2 replicas + PDB,
Kubernetes fencing (resourceVersion preconditions + owner stamp on acquire).
Phase 7 done: controller metrics (rollouts, duration, checks, active,
canary weight, locks) with every known label pre-created at 0, controller
PodMonitor, owner/rollout_id on log lines, Grafana dashboard as a sidecar
ConfigMap, rollout alerts, optional Gmail email via git-ignored values.
Phase 8 done: experiment scripts (scripts/reset.sh, experiment.sh,
failover.sh via kubectl proxy), k6 JSON summary line, make reset |
experiment | failover, 20 runs in docs/results.csv, medians in
docs/results.md.
Phase 9 done: make lint (golangci-lint via go run, .golangci.yml), make
build, scripts/e2e.sh + make e2e, GitHub Actions CI (lint/test/build job
and a kind e2e job with diagnostics on failure), full README with the
Grafana screenshot in docs/img.
Extras done: crash failover (failover.sh MODE=graceful|force|kill), tuning
experiment (INTERVAL=10s, interval column in results.csv), 12 live failure
scenarios written up in docs/scenarios.md. Fixed: a rollout in a namespace
without RBAC stuck in Pending (stamp now skips forbidden like not found;
TestForbiddenNamespaceEndsRollout). Loki skipped.
