package metrics

import "github.com/prometheus/client_golang/prometheus"

type Controller struct {
	Registry      *prometheus.Registry
	LocksAcquired prometheus.Counter
	LocksLost     *prometheus.CounterVec
	LocksReleased prometheus.Counter
	LocksHeld     prometheus.Gauge
	LockErrors    *prometheus.CounterVec
}
