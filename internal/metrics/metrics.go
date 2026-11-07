package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

func New() *Controller {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	f := promauto.With(reg)
	m := &Controller{
		Registry: reg,
		RolloutsTotal: f.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "rollouts_total",
			Help: "Rollouts this replica finished, by app and result (succeeded or rolled_back).",
		}, []string{"rollout_namespace", "app", "result"}),
		RolloutDuration: f.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "rollout_duration_seconds",
			Help:    "Time from creating a rollout to finishing it, by result.",
			Buckets: rolloutDurationBuckets,
		}, []string{"result"}),
		AnalysisChecks: f.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "analysis_checks_total",
			Help: "Analysis checks this replica ran, by verdict.",
		}, []string{"verdict"}),
		ActiveRollouts: f.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: "active_rollouts",
			Help: "Active rollouts in MongoDB at this replica's last scan.",
		}),
		CanaryWeight: f.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Name: "weight_percent",
			Help: "Share of an app's ready pods that run the canary, reported by the rollout's owner.",
		}, []string{"app"}),
		LocksAcquired: f.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_acquisitions_total",
			Help: "Rollout locks this replica acquired.",
		}),
		LocksLost: f.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_losses_total",
			Help: "Rollout locks this replica lost while working, by reason.",
		}, []string{"reason"}),
		LocksReleased: f.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_released_total",
			Help: "Rollout locks this replica gave back (rollout finished or shutdown).",
		}),
		LocksHeld: f.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Name: "locks_held",
			Help: "Rollout locks this replica holds right now.",
		}),
		LockErrors: f.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_errors_total",
			Help: "Redis errors on lock operations, by operation.",
		}, []string{"op"}),
	}
	m.initLabels()
	return m
}

func (m *Controller) initLabels() {
	for _, r := range results {
		m.RolloutDuration.WithLabelValues(r)
	}
	for _, v := range verdicts {
		m.AnalysisChecks.WithLabelValues(v)
	}
	for _, r := range lossReasons {
		m.LocksLost.WithLabelValues(r)
	}
	for _, op := range lockOps {
		m.LockErrors.WithLabelValues(op)
	}
}

func (m *Controller) TrackApp(namespace, app string) {
	for _, r := range results {
		m.RolloutsTotal.WithLabelValues(namespace, app, r)
	}
}
