package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestLockMetricsAreRegistered(t *testing.T) {
	m := New()
	m.LocksAcquired.Inc()
	m.LocksLost.WithLabelValues(ReasonRenewRejected).Inc()
	m.LocksReleased.Inc()
	m.LocksHeld.Set(2)
	m.LockErrors.WithLabelValues(OpAcquire).Inc()

	for _, name := range []string{
		"canary_lock_acquired_total", "canary_lock_lost_total", "canary_lock_released_total",
		"canary_locks_held", "canary_lock_errors_total", "go_goroutines",
	} {
		n, err := testutil.GatherAndCount(m.Registry, name)
		if err != nil || n == 0 {
			t.Errorf("%s: %d series, err %v", name, n, err)
		}
	}
	if err := testutil.GatherAndCompare(m.Registry, strings.NewReader(`
# HELP canary_lock_lost_total Rollout locks this replica lost while working, by reason.
# TYPE canary_lock_lost_total counter
canary_lock_lost_total{reason="renew_rejected"} 1
`), "canary_lock_lost_total"); err != nil {
		t.Error(err)
	}
}
