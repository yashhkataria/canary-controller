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
	return &Controller{
		Registry: reg,
		LocksAcquired: f.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_acquired_total",
			Help: "Rollout locks this replica acquired.",
		}),
		LocksLost: f.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "lock_lost_total",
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
}
