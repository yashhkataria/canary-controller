package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetricNames(t *testing.T) {
	m := New()
	m.RolloutsTotal.WithLabelValues("default", "demo", ResultSucceeded).Inc()
	m.RolloutDuration.WithLabelValues(ResultSucceeded).Observe(90)
	m.AnalysisChecks.WithLabelValues("pass").Inc()
	m.ActiveRollouts.Set(1)
	m.CanaryWeight.WithLabelValues("demo").Set(50)
	m.LocksAcquired.Inc()
	m.LocksLost.WithLabelValues(ReasonRenewRejected).Inc()
	m.LocksReleased.Inc()
	m.LocksHeld.Set(1)
	m.LockErrors.WithLabelValues(OpAcquire).Inc()

	for _, name := range []string{
		"canary_rollouts_total", "canary_rollout_duration_seconds", "canary_analysis_checks_total",
		"canary_active_rollouts", "canary_weight_percent", "canary_lock_acquisitions_total",
		"canary_lock_losses_total", "canary_lock_released_total", "canary_locks_held",
		"canary_lock_errors_total", "go_goroutines",
	} {
		if n, err := testutil.GatherAndCount(m.Registry, name); err != nil || n == 0 {
			t.Errorf("%s: %d series, err %v", name, n, err)
		}
	}
	if err := testutil.GatherAndCompare(m.Registry, strings.NewReader(`
# HELP canary_weight_percent Share of an app's ready pods that run the canary, reported by the rollout's owner.
# TYPE canary_weight_percent gauge
canary_weight_percent{app="demo"} 50
`), "canary_weight_percent"); err != nil {
		t.Error(err)
	}
}

func TestDurationBuckets(t *testing.T) {
	m := New()
	m.RolloutDuration.WithLabelValues(ResultRolledBack).Observe(37)
	if n := testutil.CollectAndCount(m.RolloutDuration); n != len(results) {
		t.Errorf("duration series = %d, want one per result (%d)", n, len(results))
	}
	for i := 1; i < len(rolloutDurationBuckets); i++ {
		if rolloutDurationBuckets[i] <= rolloutDurationBuckets[i-1] {
			t.Fatalf("buckets not increasing: %v", rolloutDurationBuckets)
		}
	}
}

func TestKnownLabelsStartAtZero(t *testing.T) {
	m := New()
	want := `
# HELP canary_analysis_checks_total Analysis checks this replica ran, by verdict.
# TYPE canary_analysis_checks_total counter
canary_analysis_checks_total{verdict="fail"} 0
canary_analysis_checks_total{verdict="inconclusive"} 0
canary_analysis_checks_total{verdict="pass"} 0
# HELP canary_lock_losses_total Rollout locks this replica lost while working, by reason.
# TYPE canary_lock_losses_total counter
canary_lock_losses_total{reason="renew_error"} 0
canary_lock_losses_total{reason="renew_rejected"} 0
`
	if err := testutil.GatherAndCompare(m.Registry, strings.NewReader(want),
		"canary_analysis_checks_total", "canary_lock_losses_total"); err != nil {
		t.Errorf("a fresh registry must expose every known label at 0, so the first event is a visible increase:\n%v", err)
	}
	m.TrackApp("default", "demo")
	if err := testutil.GatherAndCompare(m.Registry, strings.NewReader(`
# HELP canary_rollouts_total Rollouts this replica finished, by app and result (succeeded or rolled_back).
# TYPE canary_rollouts_total counter
canary_rollouts_total{app="demo",result="rolled_back",rollout_namespace="default"} 0
canary_rollouts_total{app="demo",result="succeeded",rollout_namespace="default"} 0
`), "canary_rollouts_total"); err != nil {
		t.Errorf("TrackApp must create both outcomes at 0:\n%v", err)
	}
	if n := testutil.CollectAndCount(m.LockErrors); n != 3 {
		t.Errorf("lock error series = %d, want 3", n)
	}
}

func TestNoLabelPrometheusOverwrites(t *testing.T) {
	reserved := map[string]bool{"namespace": true, "pod": true, "container": true, "job": true, "instance": true, "endpoint": true, "service": true}
	m := New()
	m.TrackApp("default", "demo")
	m.CanaryWeight.WithLabelValues("demo")
	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		for _, mt := range f.GetMetric() {
			for _, l := range mt.GetLabel() {
				if reserved[l.GetName()] {
					t.Errorf("%s uses label %q, which Prometheus replaces with the scrape target's value (ours becomes exported_%s)",
						f.GetName(), l.GetName(), l.GetName())
				}
			}
		}
	}
}
