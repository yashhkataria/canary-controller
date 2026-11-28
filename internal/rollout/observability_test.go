package rollout

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/yashhkataria/canary-controller/internal/k8s"
	"github.com/yashhkataria/canary-controller/internal/metrics"
)

func TestSucceededRolloutMetrics(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	m := h.engine.metrics

	h.runUntil(PhaseAnalyzing, 20)
	if got := testutil.ToFloat64(m.CanaryWeight.WithLabelValues("demo")); got != 10 {
		t.Errorf("weight at step 1 = %v, want 10", got)
	}
	if got := testutil.ToFloat64(m.ActiveRollouts); got != 1 {
		t.Errorf("active rollouts = %v, want 1", got)
	}

	h.runUntil(PhaseSucceeded, 80)
	h.tick()

	if got := testutil.ToFloat64(m.RolloutsTotal.WithLabelValues("default", "demo", metrics.ResultSucceeded)); got != 1 {
		t.Errorf("rollouts_total{succeeded} = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.RolloutsTotal.WithLabelValues("default", "demo", metrics.ResultRolledBack)); got != 0 {
		t.Errorf("rollouts_total{rolled_back} = %v, want 0", got)
	}
	if got := histogramCount(t, m, metrics.ResultSucceeded); got != 1 {
		t.Errorf("succeeded duration observations = %d, want 1", got)
	}
	if got := histogramCount(t, m, metrics.ResultRolledBack); got != 0 {
		t.Errorf("rolled_back duration observations = %d, want 0", got)
	}
	if got := histogramSum(t, m, metrics.ResultSucceeded); got <= 0 || got != h.rollout().FinishedAt.Sub(h.rollout().CreatedAt).Seconds() {
		t.Errorf("recorded duration %vs, want finishedAt - createdAt = %vs", got, h.rollout().FinishedAt.Sub(h.rollout().CreatedAt).Seconds())
	}
	if got := testutil.ToFloat64(m.AnalysisChecks.WithLabelValues(string(VerdictPass))); got != 6 {
		t.Errorf("analysis_checks_total{pass} = %v, want 6 (2 per step x 3 steps)", got)
	}
	if got := testutil.ToFloat64(m.CanaryWeight.WithLabelValues("demo")); got != 0 {
		t.Errorf("weight after promotion = %v, want 0", got)
	}
	if got := testutil.ToFloat64(m.ActiveRollouts); got != 0 {
		t.Errorf("active rollouts after finishing = %v, want 0", got)
	}
}

func TestOutcomeSeriesExistBeforeTheFirstFinish(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	m := h.engine.metrics
	h.tick()
	for _, result := range []string{metrics.ResultSucceeded, metrics.ResultRolledBack} {
		if n := testutil.CollectAndCount(m.RolloutsTotal); n != 2 {
			t.Fatalf("after one scan: %d outcome series, want 2 (succeeded and rolled_back at 0)", n)
		}
		if got := testutil.ToFloat64(m.RolloutsTotal.WithLabelValues("default", "demo", result)); got != 0 {
			t.Errorf("%s = %v before any rollout finished, want 0", result, got)
		}
	}
}

func TestRolledBackRolloutMetrics(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	m := h.engine.metrics
	h.runUntil(PhaseAnalyzing, 20)
	h.analyzer.verdicts = []Verdict{VerdictFail}
	h.runUntil(PhaseRolledBack, 30)

	if got := testutil.ToFloat64(m.RolloutsTotal.WithLabelValues("default", "demo", metrics.ResultRolledBack)); got != 1 {
		t.Errorf("rollouts_total{rolled_back} = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.AnalysisChecks.WithLabelValues(string(VerdictFail))); got != 1 {
		t.Errorf("analysis_checks_total{fail} = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.CanaryWeight.WithLabelValues("demo")); got != 0 {
		t.Errorf("weight after rollback = %v, want 0", got)
	}
}

func TestRejectedFinishIsNotCounted(t *testing.T) {
	h := newHarness(t, []int{100})
	m := h.engine.metrics
	h.runUntil(PhasePromoting, 40)
	for i := 0; i < 6; i++ {
		h.markReady()
		if err := h.engine.Reconcile(context.Background(), h.rollout()); err != nil {
			t.Fatalf("setup reconcile: %v", err)
		}
		if !h.rollout().Active {
			t.Fatal("setup: finished before the stale write could be tried")
		}
		if c, _ := h.deployment("demo-canary"); c == 0 {
			h.markReady()
			break
		}
	}

	stale := h.rollout()
	h.setPhase(PhasePromoting)
	if err := h.engine.Reconcile(context.Background(), stale); err == nil {
		t.Fatal("stale finish was accepted")
	}
	if got := testutil.ToFloat64(m.RolloutsTotal.WithLabelValues("default", "demo", metrics.ResultSucceeded)); got != 0 {
		t.Errorf("a rejected finish was counted: rollouts_total{succeeded} = %v", got)
	}
}

func TestChecksCountedOncePerStoredCheck(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	m := h.engine.metrics
	h.runUntil(PhaseAnalyzing, 20)

	stale := h.rollout()
	h.setPhase(PhaseAnalyzing)
	h.now = h.now.Add(time.Minute)
	if err := h.engine.Reconcile(context.Background(), stale); err == nil {
		t.Fatal("stale check write was accepted")
	}
	if got := testutil.ToFloat64(m.AnalysisChecks.WithLabelValues(string(VerdictPass))); got != 0 {
		t.Errorf("a check whose write was rejected was counted: %v", got)
	}
}

func TestEveryEngineLogLineNamesTheRollout(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	var buf bytes.Buffer
	h.engine = NewEngine(h.store, k8s.NewFromClientset(h.cs), h.analyzer, EngineOptions{
		Owner:  "controller-0",
		Logger: slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})).With("owner", "controller-0"),
		Now:    func() time.Time { return h.now },
	})
	h.analyzer.verdicts = []Verdict{VerdictPass, VerdictPass, VerdictPass, VerdictPass, VerdictFail}
	h.runUntil(PhaseRolledBack, 80)

	lines := 0
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("not JSON: %s", sc.Text())
		}
		lines++
		if line["rollout_id"] != h.id.Hex() || line["owner"] != "controller-0" {
			t.Errorf("log line without rollout_id or owner: %s", strings.TrimSpace(sc.Text()))
		}
	}
	if lines < 5 {
		t.Fatalf("only %d log lines; the test proves nothing", lines)
	}
}

func histogramCount(t *testing.T, m *metrics.Controller, result string) uint64 {
	t.Helper()
	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() != "canary_rollout_duration_seconds" {
			continue
		}
		for _, mt := range f.GetMetric() {
			for _, l := range mt.GetLabel() {
				if l.GetName() == "result" && l.GetValue() == result {
					return mt.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}

func histogramSum(t *testing.T, m *metrics.Controller, result string) float64 {
	t.Helper()
	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() != "canary_rollout_duration_seconds" {
			continue
		}
		for _, mt := range f.GetMetric() {
			for _, l := range mt.GetLabel() {
				if l.GetName() == "result" && l.GetValue() == result {
					return mt.GetHistogram().GetSampleSum()
				}
			}
		}
	}
	return -1
}

func TestVerdictLabelsMatchMetrics(t *testing.T) {
	pairs := map[Verdict]string{VerdictPass: metrics.VerdictPass, VerdictFail: metrics.VerdictFail, VerdictInconclusive: metrics.VerdictInconclusive}
	for v, label := range pairs {
		if string(v) != label {
			t.Errorf("verdict %q is pre-created in metrics as %q", v, label)
		}
	}
}
