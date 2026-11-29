package rollout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/yashhkataria/canary-controller/internal/k8s"
	"github.com/yashhkataria/canary-controller/internal/lock"
	"github.com/yashhkataria/canary-controller/internal/logging"
	"github.com/yashhkataria/canary-controller/internal/metrics"
)

func (e *Engine) claim(base context.Context, r Rollout) (context.Context, bool) {
	e.mu.Lock()
	h := e.held[r.ID]
	e.mu.Unlock()
	if h != nil && h.ctx.Err() == nil {
		return h.ctx, true
	}

	log := logging.From(base)
	l, err := e.locker.Acquire(base, lock.Key(r.ID.Hex()))
	if err != nil {
		e.metrics.LockErrors.WithLabelValues(metrics.OpAcquire).Inc()
		log.Warn("acquire lock", "err", err)
		return nil, false
	}
	if l == nil {
		return nil, false
	}
	if err := e.stamp(base, r, l.Value()); err != nil {
		log.Warn("could not fence the deployments for this takeover; releasing the lock and retrying next tick", "err", err)
		if _, rerr := l.Release(context.Background()); rerr != nil {
			e.metrics.LockErrors.WithLabelValues(metrics.OpRelease).Inc()
		}
		return nil, false
	}

	ctx, cancel := context.WithCancel(base)
	h = &heldLock{app: r.App, lock: l, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	e.mu.Lock()
	e.held[r.ID] = h
	e.metrics.LocksHeld.Set(float64(len(e.held)))
	e.mu.Unlock()
	e.metrics.LocksAcquired.Inc()
	log.Info("lock acquired", "lock", l.Key(), "ttl", e.locker.TTL().String())

	go e.keepRenewing(r.ID, h)
	return ctx, true
}

func (e *Engine) keepRenewing(id bson.ObjectID, h *heldLock) {
	defer close(h.done)
	log := logging.From(h.ctx)
	ticker := time.NewTicker(e.locker.TTL() / 3)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			ok, err := h.lock.Renew(context.Background())
			switch {
			case err != nil:
				e.metrics.LockErrors.WithLabelValues(metrics.OpRenew).Inc()
				e.metrics.LocksLost.WithLabelValues(metrics.ReasonRenewError).Inc()
				log.Warn("lock renewal failed; stopping work on this rollout", "err", err)
			case !ok:
				e.metrics.LocksLost.WithLabelValues(metrics.ReasonRenewRejected).Inc()
				log.Warn("lock expired or taken by another replica; stopping work on this rollout")
			default:
				continue
			}
			e.forget(id, h)
			return
		}
	}
}

func (e *Engine) forget(id bson.ObjectID, h *heldLock) {
	h.cancel()
	e.metrics.CanaryWeight.DeleteLabelValues(h.app)
	e.mu.Lock()
	if e.held[id] == h {
		delete(e.held, id)
	}
	e.metrics.LocksHeld.Set(float64(len(e.held)))
	e.mu.Unlock()
}

func (e *Engine) release(id bson.ObjectID) {
	e.mu.Lock()
	h := e.held[id]
	delete(e.held, id)
	e.metrics.LocksHeld.Set(float64(len(e.held)))
	e.mu.Unlock()
	if h == nil {
		return
	}
	h.cancel()
	<-h.done
	e.metrics.CanaryWeight.DeleteLabelValues(h.app)

	ok, err := h.lock.Release(context.Background())
	switch {
	case err != nil:
		e.metrics.LockErrors.WithLabelValues(metrics.OpRelease).Inc()
		e.logger.Warn("release lock", "rollout_id", id.Hex(), "err", err)
	case ok:
		e.metrics.LocksReleased.Inc()
		e.logger.Info("lock released", "rollout_id", id.Hex())
	}
}

func (e *Engine) releaseFinished(active []Rollout) {
	stillActive := map[bson.ObjectID]bool{}
	for _, r := range active {
		stillActive[r.ID] = true
	}
	for _, id := range e.heldIDs() {
		if !stillActive[id] {
			e.release(id)
		}
	}
}

func (e *Engine) ReleaseAll() {
	for _, id := range e.heldIDs() {
		e.release(id)
	}
}

func (e *Engine) heldIDs() []bson.ObjectID {
	e.mu.Lock()
	defer e.mu.Unlock()
	ids := make([]bson.ObjectID, 0, len(e.held))
	for id := range e.held {
		ids = append(ids, id)
	}
	return ids
}

func (e *Engine) stamp(ctx context.Context, r Rollout, epoch string) error {
	annotations := map[string]string{k8s.OwnerAnnotation: epoch}
	for _, name := range []string{k8s.StableName(r.App), k8s.CanaryName(r.App)} {
		err := e.cluster.Stamp(ctx, r.Namespace, name, annotations)
		if err != nil && !errors.Is(err, k8s.ErrNotFound) && !errors.Is(err, k8s.ErrForbidden) {
			return err
		}
	}
	return nil
}

func (e *Engine) takeOwnership(ctx context.Context, r Rollout) error {
	previous := r.Owner
	if previous == "" {
		previous = "none"
	}
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	return e.save(ctx, r, func(x *Rollout) { x.Owner = e.owner }, EventOwnerChanged,
		fmt.Sprintf("owner %s -> %s", previous, e.owner))
}
