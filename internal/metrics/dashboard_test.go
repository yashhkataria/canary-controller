package metrics

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const dashboardPath = "../../deploy/monitoring/dashboards/canary-rollouts.json"

type dashboard struct {
	UID    string `json:"uid"`
	Panels []struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		Targets []struct {
			Expr string `json:"expr"`
		} `json:"targets"`
	} `json:"panels"`
}

func loadDashboard(t *testing.T) dashboard {
	t.Helper()
	b, err := os.ReadFile(dashboardPath)
	if err != nil {
		t.Fatalf("read dashboard: %v", err)
	}
	var d dashboard
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("dashboard is not valid JSON: %v", err)
	}
	return d
}

func TestDashboardHasRequiredPanels(t *testing.T) {
	d := loadDashboard(t)
	var titles []string
	for _, p := range d.Panels {
		titles = append(titles, p.Title)
	}
	for _, want := range []string{
		"Requests per second by track", "Error rate by track", "p99 latency by track",
		"Canary weight over time", "Rollout outcomes (selected range)",
	} {
		if !slices.Contains(titles, want) {
			t.Errorf("dashboard is missing panel %q (has %v)", want, titles)
		}
	}
	if d.UID == "" {
		t.Error("dashboard needs a stable uid")
	}
}

func TestDashboardQueriesUseRealMetrics(t *testing.T) {
	m := New()
	m.TrackApp("default", "demo")
	m.RolloutDuration.WithLabelValues(ResultSucceeded)
	m.AnalysisChecks.WithLabelValues("pass")
	m.CanaryWeight.WithLabelValues("demo")
	m.LocksLost.WithLabelValues(ReasonRenewError)
	m.LockErrors.WithLabelValues(OpAcquire)
	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"http_requests_total": true, "http_request_duration_seconds_bucket": true}
	for _, f := range fams {
		known[f.GetName()] = true
		if f.GetType().String() == "HISTOGRAM" {
			known[f.GetName()+"_bucket"] = true
		}
	}

	metricName := regexp.MustCompile(`\b(canary_[a-z_]+|http_[a-z_]+)\b`)
	for _, p := range loadDashboard(t).Panels {
		if p.Type == "row" {
			continue
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %q has no query", p.Title)
		}
		for _, tg := range p.Targets {
			if strings.Count(tg.Expr, "(") != strings.Count(tg.Expr, ")") || strings.Count(tg.Expr, "{") != strings.Count(tg.Expr, "}") {
				t.Errorf("panel %q: unbalanced brackets in %s", p.Title, tg.Expr)
			}
			names := metricName.FindAllString(tg.Expr, -1)
			if len(names) == 0 {
				t.Errorf("panel %q queries no known metric: %s", p.Title, tg.Expr)
			}
			for _, n := range names {
				if !known[n] {
					t.Errorf("panel %q uses %s, which no code exports", p.Title, n)
				}
			}
		}
	}
}
