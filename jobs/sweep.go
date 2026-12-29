package jobs

import (
	"context"
	"time"

	"github.com/bboxsys/platform/workqueue"
)

// runGrace is how long past its deadline a running job is left to its
// worker before the sweeper fails it: the worker's own deadline ends it
// first unless its process stopped.
const runGrace = time.Minute

func (s *Service) sweepLoop(ctx context.Context) {
	defer close(s.done)
	t := time.NewTicker(s.cfg.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep expires the jobs that waited too long: an approval past its
// expiry, a queued job past its deadline, and fails a running job well
// past its deadline (its worker stopped), as interrupted when its kind is
// AtMostOnce or not registered here: a process that does not know the kind
// cannot say that the run may simply be asked for again. The service runs
// it every Config.SweepEvery.
func (s *Service) Sweep(ctx context.Context) {
	ids, err := s.ids(ctx)
	if err != nil {
		s.log.WarnE().Msg("jobs: sweep could not list the records")
		return
	}
	for _, id := range ids {
		rec, err := s.Get(ctx, id)
		if err != nil || rec.State.Final() {
			continue
		}
		now := s.now()
		var to State
		switch {
		case rec.State == StateAwaitingApproval && rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt):
			to = StateExpired
		case rec.State == StateQueued && rec.Deadline != nil && !now.Before(*rec.Deadline):
			to = StateExpired
		case rec.State == StateRunning && rec.Deadline != nil && now.After(rec.Deadline.Add(runGrace)):
			to = StateFailed
		default:
			continue
		}
		out, err := s.update(ctx, id, func(r *Record) error {
			if r.State != rec.State {
				return ErrConflict
			}
			if k, known := s.Kind(r.Kind); to == StateFailed && (k.AtMostOnce || !known) {
				s.interrupt(r)
				return nil
			}
			s.finish(r, to)
			if to == StateFailed {
				r.Code = 504
			}
			return nil
		})
		if err == nil {
			s.logState(out, "swept")
		}
	}
}

// outstanding is every queued job, for the reconciler to publish again:
// one whose message was lost is found, one still in the stream is dropped
// as a duplicate.
func (s *Service) outstanding(ctx context.Context) ([]workqueue.Item, error) {
	ids, err := s.ids(ctx)
	if err != nil {
		return nil, err
	}
	var out []workqueue.Item
	for _, id := range ids {
		rec, err := s.Get(ctx, id)
		if err != nil || rec.State != StateQueued {
			continue
		}
		if k, ok := s.Kind(rec.Kind); ok && k.Inline {
			continue
		}
		out = append(out, workqueue.Item{Subject: RunPrefix + rec.Kind, MsgID: rec.ID, Data: []byte(rec.ID)})
	}
	return out, nil
}
