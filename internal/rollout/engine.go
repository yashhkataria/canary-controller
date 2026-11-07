package rollout

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/yashhkataria/canary-controller/internal/k8s"
	"github.com/yashhkataria/canary-controller/internal/logging"
	"github.com/yashhkataria/canary-controller/internal/metrics"
)

func NewEngine(s Store, c Cluster, a Analyzer, o EngineOptions) *Engine {
	if o.Interval <= 0 {
		o.Interval = DefaultEngineInterval
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
	}
	if o.Metrics == nil {
		o.Metrics = metrics.New()
	}
	return &Engine{
		store: s, cluster: c, analyzer: a, owner: o.Owner, interval: o.Interval, now: o.Now, logger: o.Logger,
		locker: o.Locker, metrics: o.Metrics, held: map[bson.ObjectID]*heldLock{},
	}
}

func (e *Engine) Run(ctx context.Context) {
	e.logger.Info("rollout engine started", "interval", e.interval.String(), "owner", e.owner, "locking", e.locker != nil)
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		e.Tick(ctx)
		select {
		case <-ctx.Done():
			e.ReleaseAll()
			e.logger.Info("rollout engine stopped")
			return
		case <-ticker.C:
		}
	}
}

func (e *Engine) Tick(ctx context.Context) {
	work := context.WithoutCancel(ctx)

	listCtx, cancel := context.WithTimeout(work, reconcileTimeout)
	active, err := e.store.ListActive(listCtx)
	cancel()
	if err != nil {
		e.logger.Warn("list active rollouts", "err", err)
		return
	}
	e.metrics.ActiveRollouts.Set(float64(len(active)))
	for _, r := range active {
		e.metrics.TrackApp(r.Namespace, r.App)
	}

	if e.locker != nil {
		e.releaseFinished(active)
	}

	for _, r := range active {
		if ctx.Err() != nil {
			return
		}
		log := e.logger.With("rollout_id", r.ID.Hex(), "app", r.Namespace+"/"+r.App, "phase", string(r.Phase))
		base := logging.With(work, log)
		if e.locker != nil {
			lockCtx, ok := e.claim(base, r)
			if !ok {
				continue
			}
			base = lockCtx
			if r.Owner != e.owner {
				e.logResult(log, e.takeOwnership(base, r), base)
				continue
			}
		}
		rctx, cancel := context.WithTimeout(base, reconcileTimeout)
		err := e.Reconcile(rctx, r)
		cancel()
		e.logResult(log, err, base)
	}
}

func (e *Engine) logResult(log *slog.Logger, err error, lockCtx context.Context) {
	switch {
	case err == nil:
	case lockCtx.Err() != nil:
		log.Warn("stopped working on rollout: lock lost", "err", err)
	case errors.Is(err, ErrVersionConflict):
		log.Info("rollout changed while reconciling; retrying next tick")
	case errors.Is(err, k8s.ErrConflict):
		log.Info("deployment changed since it was read; patch refused, retrying next tick")
	default:
		log.Warn("reconcile failed; retrying next tick", "err", err)
	}
}
