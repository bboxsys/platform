package workqueue

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// DefaultReconcileInterval is the interval StartReconciler uses when given
// zero.
const DefaultReconcileInterval = 5 * time.Minute

// Outstanding returns the work the product still owes, read from its own
// store: for example records with a marker that says they need doing. It is
// the product's record of the work, not the stream's.
type Outstanding func(ctx context.Context) ([]Item, error)

// Reconcile publishes every item fn returns. Items still in the stream from
// an earlier publish within the duplicate window are dropped by JetStream,
// so it is safe to call at any time. It returns how many items were new to
// the stream. A failed publish does not stop the others; the error reports
// how many failed and the first cause.
func (q *Queue) Reconcile(ctx context.Context, fn Outstanding) (published int, err error) {
	items, err := fn(ctx)
	if err != nil {
		return 0, fmt.Errorf("workqueue: outstanding: %w", err)
	}
	var failed int
	var first error
	for _, it := range items {
		if ctx.Err() != nil {
			return published, ctx.Err()
		}
		dup, perr := q.Publish(ctx, it)
		if perr != nil {
			failed++
			if first == nil {
				first = perr
			}
			continue
		}
		if !dup {
			published++
		}
	}
	if failed > 0 {
		return published, fmt.Errorf("workqueue: %d of %d outstanding items not published: %w", failed, len(items), first)
	}
	return published, nil
}

// Reconciler calls Reconcile at start and on an interval until stopped.
type Reconciler struct {
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// StartReconciler runs Reconcile with fn now and every interval (zero means
// DefaultReconcileInterval) until ctx ends or Stop is called. Keep the
// interval shorter than the stream's duplicate window: an item still
// waiting when its id has left the window is queued a second time, which a
// handler must treat as already done.
func (q *Queue) StartReconciler(ctx context.Context, fn Outstanding, interval time.Duration) *Reconciler {
	if interval <= 0 {
		interval = DefaultReconcileInterval
	}
	ctx, cancel := context.WithCancel(ctx)
	r := &Reconciler{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			n, err := q.Reconcile(ctx, fn)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				q.log.WarnE().Str("stream", q.name).Err(err).Msg("workqueue: reconcile")
			} else if n > 0 {
				q.log.InfoE().Str("stream", q.name).Int("published", n).Msg("workqueue: reconciled")
			}
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	return r
}

// Stop ends the reconciler and waits for a pass in progress to return.
func (r *Reconciler) Stop() {
	r.once.Do(r.cancel)
	<-r.done
}
