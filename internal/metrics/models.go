package metrics

import "github.com/prometheus/client_golang/prometheus"

type Controller struct {
	Registry        *prometheus.Registry
	RolloutsTotal   *prometheus.CounterVec
	RolloutDuration *prometheus.HistogramVec
	AnalysisChecks  *prometheus.CounterVec
	ActiveRollouts  prometheus.Gauge
	CanaryWeight    *prometheus.GaugeVec
	LocksAcquired   prometheus.Counter
	LocksLost       *prometheus.CounterVec
	LocksReleased   prometheus.Counter
	LocksHeld       prometheus.Gauge
	LockErrors      *prometheus.CounterVec
}
