package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/workqueue"
	"github.com/nats-io/nats.go"
)

// Job is one run of a job, as a handler sees it.
type Job struct {
	ID        string
	Kind      string
	Payload   json.RawMessage
	Requester string
	Origin    string
	// Attempt counts runs of this job, from 1.
	Attempt int

	s        *Service
	mu       sync.Mutex
	reported time.Time
}

// Progress reports how far the run has come: a percent (0 to 100) and a
// short note a person reads. Reports closer together than a second are
// dropped, but the last one before the end is kept by the end itself.
// It never fails the run.
func (j *Job) Progress(percent int, note string) {
	j.mu.Lock()
	now := j.s.now()
	if now.Sub(j.reported) < time.Second && percent < 100 {
		j.mu.Unlock()
		return
	}
	j.reported = now
	j.mu.Unlock()
	percent = max(0, min(100, percent))
	if len(note) > 200 {
		note = note[:200]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = j.s.update(ctx, j.ID, func(r *Record) error {
		if r.State != StateRunning {
			return ErrConflict
		}
		r.Progress = &Progress{Percent: percent, Note: note}
		return nil
	})
}

// Decode reads the payload into v.
func (j *Job) Decode(v any) error {
	return json.Unmarshal(j.Payload, v)
}

// Handler does one run of a job and answers its result, a JSON object of
// at most 64 KiB (nil for none). ctx ends when the job is cancelled or its
// time runs out. An error is retried until the kind's Attempts (never for
// an AtMostOnce kind); wrap it with Permanent or Fail to fail the job at
// once.
type Handler func(ctx context.Context, j *Job) (json.RawMessage, error)

type failure struct {
	code int
	err  error
}

func (f *failure) Error() string { return f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

// Fail fails the job at once with an HTTP-like status code for its
// record. The error's text is never stored.
func Fail(code int, err error) error {
	if err == nil {
		err = errors.New("failed")
	}
	return &failure{code: code, err: err}
}

// Permanent fails the job at once, with no code.
func Permanent(err error) error { return Fail(0, err) }

// WorkerConfig configures one worker of a kind.
type WorkerConfig struct {
	// Concurrency is how many runs this process does at once; zero means 1.
	Concurrency int
	// Backoff overrides the delays between attempts; empty means
	// workqueue's.
	Backoff []time.Duration
	// OnError receives a failed run's error with its job id, for the
	// product to log as it may; the record never holds it.
	OnError func(id string, err error)
	// ackWait, when set (tests), is how long an unanswered delivery stays
	// with its worker; zero means workqueue's.
	ackWait time.Duration
}

// Worker runs one kind's jobs until it is stopped.
type Worker struct {
	c *workqueue.Consumer
}

// Stop stops taking jobs and waits for runs in progress, as long as ctx
// allows; a run still going then is delivered again later (which ends the
// job of an AtMostOnce kind as interrupted).
func (w *Worker) Stop(ctx context.Context) error {
	return w.c.Stop(ctx)
}

// Work runs handler for every job of kind, in this process, until Stop.
// Every process that works a kind shares its jobs.
func (s *Service) Work(ctx context.Context, kind string, cfg WorkerConfig, handler Handler) (*Worker, error) {
	k, ok := s.Kind(kind)
	if !ok {
		return nil, ErrUnknownKind
	}
	attempts := or(k.Attempts, DefaultAttempts)
	c, err := s.queue.Consume(ctx, workqueue.ConsumerConfig{
		Name:          "jobs_" + strings.NewReplacer(".", "_", "-", "_").Replace(kind),
		Subject:       RunPrefix + kind,
		Concurrency:   cfg.Concurrency,
		AckWait:       cfg.ackWait,
		MaxDeliveries: attempts + 2,
		Backoff:       cfg.Backoff,
		OnFailed: func(ctx context.Context, f workqueue.Failure) {
			s.ranOut(ctx, k, string(f.Data))
		},
	}, func(ctx context.Context, m workqueue.Message) error {
		return s.run(ctx, k, attempts, cfg, handler, string(m.Data), m.Attempt)
	})
	if err != nil {
		return nil, err
	}
	return &Worker{c: c}, nil
}

// ranOut ends a job whose every delivery went unanswered: the worker's
// process stopped, or the bucket did not answer.
func (s *Service) ranOut(ctx context.Context, k Kind, id string) {
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State.Final() {
			return ErrConflict
		}
		if k.AtMostOnce && r.State == StateRunning {
			s.interrupt(r)
			return nil
		}
		s.finish(r, StateFailed)
		return nil
	})
	if err == nil {
		s.logState(rec, "failed: attempts ran out")
	}
}

// run is one delivery of a job, the delivery-th of its message. It answers
// nil when the job is done with (whatever its outcome) and an error only
// for a retry.
func (s *Service) run(ctx context.Context, k Kind, attempts int, cfg WorkerConfig, handler Handler, id string, delivery int) error {
	var rec *Record
	skip, interrupted := false, false
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State != StateQueued && r.State != StateRunning {
			skip = true
			return ErrConflict
		}
		// A job that is queued again was started before its kind became
		// AtMostOnce, and an attempt failed.
		if interrupted = k.AtMostOnce && (r.State == StateRunning || r.Attempts > 0); interrupted {
			if r.State == StateRunning && delivery <= 1 {
				// The job was queued twice (the reconciler, past the
				// stream's duplicate window) and the other message's run
				// goes on: that message, or the sweep, ends the job.
				skip = true
				return ErrConflict
			}
			s.interrupt(r)
			return nil
		}
		if r.Cancel != nil {
			s.finish(r, StateCancelled)
			return nil
		}
		now := s.now().UTC()
		if r.Deadline != nil && !now.Before(*r.Deadline) {
			s.finish(r, StateExpired)
			return nil
		}
		r.State = StateRunning
		r.Attempts++
		r.StartedAt = &now
		r.Progress = nil
		return nil
	})
	if errors.Is(err, ErrNotFound) || skip {
		return nil
	}
	if err != nil {
		return err // the bucket did not answer: try again
	}
	if interrupted {
		s.logState(rec, "interrupted")
		return nil
	}
	if rec.State != StateRunning {
		s.logState(rec, "not run")
		return nil
	}
	s.logState(rec, "running")

	timeout := or(k.Timeout, DefaultTimeout)
	runCtx, stop := context.WithTimeout(ctx, timeout)
	if rec.Deadline != nil {
		var stopDL context.CancelFunc
		runCtx, stopDL = context.WithDeadline(runCtx, *rec.Deadline)
		defer stopDL()
	}
	runCtx, cancelRun := context.WithCancelCause(runCtx)
	defer stop()
	defer cancelRun(nil)
	sub, err := s.nc.Subscribe(CancelPrefix+id, func(*nats.Msg) { cancelRun(errCancelled) })
	if err == nil {
		defer func() { _ = sub.Unsubscribe() }()
	}
	// A cancel that came before the subscription.
	if cur, err := s.Get(ctx, id); err == nil && cur.Cancel != nil {
		cancelRun(errCancelled)
	}

	j := &Job{ID: rec.ID, Kind: rec.Kind, Payload: rec.Payload, Requester: rec.Requester, Origin: rec.Origin, Attempt: rec.Attempts, s: s}
	start := s.now()
	result, herr := invoke(runCtx, handler, j)
	took := s.now().Sub(start)

	var final State
	code := 0
	retry, stopped := false, false
	switch {
	case errors.Is(context.Cause(runCtx), errCancelled) && !(k.AtMostOnce && herr == nil):
		// A run of an AtMostOnce kind that ended well before it heard the
		// cancel took effect, and its job says so.
		final = StateCancelled
	case herr == nil:
		final = StateSucceeded
		if len(result) > 0 {
			if obj, oerr := object(result); oerr != nil {
				final, code, herr = StateFailed, 500, oerr
			} else {
				result = obj
			}
		}
	case errors.Is(herr, context.DeadlineExceeded) || errors.Is(runCtx.Err(), context.DeadlineExceeded):
		final, code = StateFailed, 504
	default:
		var f *failure
		if errors.As(herr, &f) {
			final, code = StateFailed, f.code
		} else if k.AtMostOnce {
			// A Stop that ran out of time ended ctx under the handler.
			final, stopped = StateFailed, ctx.Err() != nil
		} else if rec.Attempts < attempts {
			retry = true
		} else {
			final = StateFailed
		}
	}
	if herr != nil && cfg.OnError != nil {
		cfg.OnError(id, herr)
	}
	wctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, uerr := s.update(wctx, id, func(r *Record) error {
		if r.State != StateRunning {
			return ErrConflict
		}
		if retry {
			r.State = StateQueued
			return nil
		}
		if stopped {
			s.interrupt(r)
			return nil
		}
		s.finish(r, final)
		r.Code = code
		if final == StateSucceeded {
			r.Result = result
			if r.Progress != nil {
				r.Progress.Percent = 100
			}
		}
		return nil
	})
	if uerr == nil {
		s.log.InfoE().Str("id", id).Str("kind", k.Name).Str("state", string(out.State)).
			Int("attempt", out.Attempts).Int("code", code).Dur("took", took).Msg("jobs: run ended")
	}
	if retry {
		return errors.New("jobs: retry")
	}
	return nil
}

// invoke runs the handler, a panic counted as a permanent failure.
func invoke(ctx context.Context, h Handler, j *Job) (result json.RawMessage, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = Fail(500, errors.New("handler panicked"))
		}
	}()
	return h(ctx, j)
}
