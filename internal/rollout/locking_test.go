package rollout

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/yashhkataria/canary-controller/internal/k8s"
	"github.com/yashhkataria/canary-controller/internal/lock"
	"github.com/yashhkataria/canary-controller/internal/metrics"
)

type replica struct {
	engine  *Engine
	metrics *metrics.Controller
	rdb     *redis.Client
}

func (h *harness) replica(owner string, rdb *redis.Client, ttl time.Duration) *replica {
	return h.replicaOn(k8s.NewFromClientset(h.cs), owner, rdb, ttl)
}

func (h *harness) replicaOn(cluster Cluster, owner string, rdb *redis.Client, ttl time.Duration) *replica {
	m := metrics.New()
	e := NewEngine(h.store, cluster, h.analyzer, EngineOptions{
		Owner:    owner,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:      func() time.Time { return h.now },
		Locker:   lock.New(rdb, owner, ttl),
		Metrics:  m,
		Interval: 50 * time.Millisecond,
	})
	h.t.Cleanup(e.ReleaseAll)
	return &replica{engine: e, metrics: m, rdb: rdb}
}

func (h *harness) writes() (patches int, version int64, events int) {
	return h.patchCount(), h.rollout().Version, len(h.store.eventTypes())
}

func (h *harness) lockKey() string { return lock.Key(h.id.Hex()) }

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) driveWith(r *replica, until Phase, maxTicks int) {
	h.t.Helper()
	for i := 0; i < maxTicks; i++ {
		r.engine.Tick(context.Background())
		if h.rollout().Phase == until {
			return
		}
		h.markReady()
		h.now = h.now.Add(5 * time.Second)
	}
	h.t.Fatalf("did not reach %s within %d ticks; at %s", until, maxTicks, h.rollout().Phase)
}

func TestOnlyTheLockHolderAdvances(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	a := h.replica("controller-a", newRedisClient(t), 5*time.Second)
	b := h.replica("controller-b", newRedisClient(t), 5*time.Second)

	for i := 0; i < 80 && h.rollout().Active; i++ {
		a.engine.Tick(context.Background())

		patches, version, events := h.writes()
		b.engine.Tick(context.Background())
		if p, v, ev := h.writes(); p != patches || v != version || ev != events {
			t.Fatalf("round %d: engine B changed things without the lock: patches %d->%d version %d->%d events %d->%d",
				i, patches, p, version, v, events, ev)
		}
		h.markReady()
		h.now = h.now.Add(5 * time.Second)
	}

	r := h.rollout()
	if r.Phase != PhaseSucceeded || r.Owner != "controller-a" {
		t.Fatalf("phase=%s owner=%q; want Succeeded, driven by controller-a", r.Phase, r.Owner)
	}
	if got := testutil.ToFloat64(a.metrics.LocksAcquired); got != 1 {
		t.Errorf("A acquired %v locks, want 1 (ownership is sticky)", got)
	}
	if got := testutil.ToFloat64(b.metrics.LocksAcquired); got != 0 {
		t.Errorf("B acquired %v locks, want 0", got)
	}
	if owners := h.store.eventsOf(EventOwnerChanged); len(owners) != 1 || owners[0].Message != "owner none -> controller-a" {
		t.Errorf("OwnerChanged events = %+v", owners)
	}

	a.engine.Tick(context.Background())
	if n := a.rdb.Exists(context.Background(), h.lockKey()).Val(); n != 0 {
		t.Error("lock still held after the rollout finished")
	}
	if got := testutil.ToFloat64(a.metrics.LocksReleased); got != 1 {
		t.Errorf("A released %v locks, want 1", got)
	}
}

func TestOtherReplicaResumesAfterRelease(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	a := h.replica("controller-a", newRedisClient(t), 5*time.Second)
	b := h.replica("controller-b", newRedisClient(t), 5*time.Second)

	h.driveWith(a, PhaseAnalyzing, 30)
	step := h.rollout().CurrentStep
	a.engine.ReleaseAll()

	b.engine.Tick(context.Background())
	if r := h.rollout(); r.Owner != "controller-b" {
		t.Fatalf("owner after A released = %q, want controller-b on B's first tick", r.Owner)
	}
	if r := h.rollout(); r.CurrentStep != step || r.Phase != PhaseAnalyzing {
		t.Errorf("takeover changed progress: step %d phase %s, want step %d Analyzing", r.CurrentStep, r.Phase, step)
	}
	h.driveWith(b, PhaseSucceeded, 80)

	var msgs []string
	for _, e := range h.store.eventsOf(EventOwnerChanged) {
		msgs = append(msgs, e.Message)
	}
	if want := []string{"owner none -> controller-a", "owner controller-a -> controller-b"}; !slices.Equal(msgs, want) {
		t.Errorf("OwnerChanged events = %v, want %v", msgs, want)
	}
}

func TestOtherReplicaResumesAfterExpiry(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	ttl := time.Second
	a := h.replica("controller-a", newRedisClient(t), ttl)
	b := h.replica("controller-b", newRedisClient(t), ttl)

	h.driveWith(a, PhaseAnalyzing, 30)
	_ = a.rdb.Close()

	waitFor(t, "A to notice it can no longer renew", 2*ttl, func() bool {
		return testutil.ToFloat64(a.metrics.LocksLost.WithLabelValues(metrics.ReasonRenewError)) == 1
	})
	b.engine.Tick(context.Background())
	if h.rollout().Owner != "controller-a" {
		t.Fatal("B took over while A's lock had not expired yet")
	}

	waitFor(t, "A's lock to expire and B to take over", 3*ttl, func() bool {
		b.engine.Tick(context.Background())
		return h.rollout().Owner == "controller-b"
	})
	h.driveWith(b, PhaseSucceeded, 80)
}

func TestLostLockStopsWorkAtOnce(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	rdb := newRedisClient(t)
	ttl := 900 * time.Millisecond
	a := h.replica("controller-a", rdb, ttl)

	h.driveWith(a, PhaseAnalyzing, 30)
	if err := rdb.Set(context.Background(), h.lockKey(), "controller-c:intruder", 10*time.Second).Err(); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "A's renewal to be rejected", 2*ttl, func() bool {
		return testutil.ToFloat64(a.metrics.LocksLost.WithLabelValues(metrics.ReasonRenewRejected)) == 1
	})
	if held := testutil.ToFloat64(a.metrics.LocksHeld); held != 0 {
		t.Errorf("A still counts %v held locks", held)
	}

	patches, version, events := h.writes()
	h.now = h.now.Add(time.Minute)
	a.engine.Tick(context.Background())
	if p, v, ev := h.writes(); p != patches || v != version || ev != events {
		t.Errorf("A kept working without its lock: patches %d->%d version %d->%d events %d->%d",
			patches, p, version, v, events, ev)
	}
	if got := rdb.Get(context.Background(), h.lockKey()).Val(); got != "controller-c:intruder" {
		t.Errorf("A overwrote the new holder's lock: %q", got)
	}
}

func TestPausedReplicaWriteIsFenced(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	a := h.replica("controller-a", newRedisClient(t), 5*time.Second)
	h.driveWith(a, PhaseAnalyzing, 30)

	seenBeforePause := h.rollout()
	h.setPhase(PhaseRollingBack)
	h.now = h.now.Add(time.Minute)

	err := a.engine.Reconcile(context.Background(), seenBeforePause)
	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale write after a pause: err = %v, want ErrVersionConflict", err)
	}
	if h.rollout().Phase != PhaseRollingBack {
		t.Errorf("stale write landed: phase = %s", h.rollout().Phase)
	}
}

func TestShutdownReleasesLocks(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	rdb := newRedisClient(t)
	a := h.replica("controller-a", rdb, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.engine.Run(ctx)
	}()
	waitFor(t, "A to acquire the lock", 2*time.Second, func() bool {
		return rdb.Exists(context.Background(), h.lockKey()).Val() == 1
	})

	cancel()
	<-done
	if n := rdb.Exists(context.Background(), h.lockKey()).Val(); n != 0 {
		t.Error("lock still in Redis after shutdown; the other replica would wait for the TTL")
	}
	if got := testutil.ToFloat64(a.metrics.LocksReleased); got != 1 {
		t.Errorf("released = %v, want 1", got)
	}
}

func TestRedisDownMeansNoWork(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	rdb := newRedisClient(t)
	a := h.replica("controller-a", rdb, 5*time.Second)
	_ = rdb.Close()

	a.engine.Tick(context.Background())
	if h.patchCount() != 0 || h.rollout().Phase != PhasePending {
		t.Errorf("worked without a lock: patches=%d phase=%s", h.patchCount(), h.rollout().Phase)
	}
	if got := testutil.ToFloat64(a.metrics.LockErrors.WithLabelValues(metrics.OpAcquire)); got != 1 {
		t.Errorf("acquire errors = %v, want 1", got)
	}
}

func (h *harness) ownerAnnotations() (stable, canary string) {
	return h.rawDeployment("demo-stable").Annotations[k8s.OwnerAnnotation],
		h.rawDeployment("demo-canary").Annotations[k8s.OwnerAnnotation]
}

func TestEveryAcquireStampsBothDeployments(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	rdb := newRedisClient(t)
	a := h.replica("controller-a", rdb, 5*time.Second)
	b := h.replica("controller-b", newRedisClient(t), 5*time.Second)

	a.engine.Tick(context.Background())
	lockA := rdb.Get(context.Background(), h.lockKey()).Val()
	if s, c := h.ownerAnnotations(); s != lockA || c != lockA {
		t.Fatalf("after A acquired: annotations stable=%q canary=%q, want A's lock value %q", s, c, lockA)
	}

	a.engine.ReleaseAll()
	b.engine.Tick(context.Background())
	lockB := rdb.Get(context.Background(), h.lockKey()).Val()
	if s, c := h.ownerAnnotations(); s != lockB || c != lockB || lockB == lockA {
		t.Fatalf("after B took over: annotations stable=%q canary=%q, want B's lock value %q", s, c, lockB)
	}
}

func TestForbiddenNamespaceEndsRollout(t *testing.T) {
	h := newHarness(t, []int{10, 100})
	h.cs.PrependReactor("*", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "demo-stable", errors.New("no Role in this namespace"))
	})
	a := h.replica("controller-a", newRedisClient(t), 5*time.Second)

	for i := 0; i < 5 && h.rollout().Active; i++ {
		a.engine.Tick(context.Background())
	}
	r := h.rollout()
	if r.Phase != PhaseRolledBack || r.Active || !strings.Contains(r.Reason, "not allowed by RBAC") {
		t.Errorf("phase=%s active=%v reason=%q; want RolledBack, inactive, a not-allowed-by-RBAC reason", r.Phase, r.Active, r.Reason)
	}
}

func TestStaleWriterAfterTakeoverIsFenced(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	h.enforceResourceVersions()
	rdb := newRedisClient(t)
	b := h.replica("controller-b", newRedisClient(t), 5*time.Second)

	frozen := &pausingCluster{Cluster: k8s.NewFromClientset(h.cs)}
	a := h.replicaOn(frozen, "controller-a", rdb, 5*time.Second)
	frozen.during = func() {
		rdb.Del(context.Background(), h.lockKey())
		b.engine.Tick(context.Background())
	}

	a.engine.Tick(context.Background())
	a.engine.Tick(context.Background())
	if r := h.rollout(); r.Phase != PhaseProgressing || r.Owner != "controller-a" {
		t.Fatalf("setup: phase=%s owner=%q", r.Phase, r.Owner)
	}

	err := a.engine.Reconcile(context.Background(), h.rollout())
	if !errors.Is(err, k8s.ErrConflict) {
		t.Fatalf("stale patch after the takeover: err = %v, want k8s.ErrConflict", err)
	}
	if h.rejected != 1 {
		t.Errorf("API server rejected %d patches, want 1", h.rejected)
	}
	if _, img := h.deployment("demo-canary"); img != "demo:v1" {
		t.Errorf("stale patch landed: canary image = %s", img)
	}
	if r := h.rollout(); r.Owner != "controller-b" {
		t.Errorf("owner = %q, want controller-b", r.Owner)
	}

	b.engine.Tick(context.Background())
	if _, img := h.deployment("demo-canary"); img != "demo:v2" || h.rejected != 1 {
		t.Errorf("new owner's own patch: canary image=%s rejected=%d; want demo:v2 and no new rejections", img, h.rejected)
	}
}

func TestWeightSeriesRemovedWhenOwnershipEnds(t *testing.T) {
	h := newHarness(t, []int{10, 50, 100})
	a := h.replica("controller-a", newRedisClient(t), 5*time.Second)
	h.driveWith(a, PhaseAnalyzing, 30)
	if n := testutil.CollectAndCount(a.metrics.CanaryWeight); n != 1 {
		t.Fatalf("owner reports %d weight series, want 1", n)
	}
	a.engine.ReleaseAll()
	if n := testutil.CollectAndCount(a.metrics.CanaryWeight); n != 0 {
		t.Errorf("former owner still reports %d weight series", n)
	}
}
