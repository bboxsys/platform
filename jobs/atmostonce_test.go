package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// workKind runs h for kind with a short wait for an answer, until the test
// ends.
func workKind(t *testing.T, s *Service, kind string, h Handler) *Worker {
	t.Helper()
	w, err := s.Work(context.Background(), kind, WorkerConfig{Concurrency: 2, Backoff: []time.Duration{10 * time.Millisecond}, ackWait: 300 * time.Millisecond}, h)
	if err != nil {
		t.Fatalf("Work: %v", err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Stop(c)
	})
	return w
}

// secondProcess is another service on the same server with a connection
// of its own.
func secondProcess(t *testing.T, s *Service, kinds ...Kind) (*Service, *nats.Conn) {
	t.Helper()
	nc, err := nats.Connect(s.nc.ConnectedUrl(), nats.NoReconnect())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	other, err := New(ctx(t), nc, Config{Logger: quiet(), SweepEvery: time.Hour, ReconcileEvery: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(other.Close)
	for _, k := range kinds {
		register(t, other, k)
	}
	return other, nc
}

func wantInterrupted(t *testing.T, rec *Record) {
	t.Helper()
	if rec.State != StateFailed || rec.Outcome != OutcomeInterrupted || rec.Code != 0 || rec.EndedAt == nil {
		t.Fatalf("state %q, outcome %q, code %d; want failed, interrupted, 0", rec.State, rec.Outcome, rec.Code)
	}
}

// The process that runs a job is gone once the run has begun: the message
// is delivered again, and no handler is called a second time.
func TestAStartedRunIsNeverStartedAgain(t *testing.T) {
	kind := Kind{Name: "test.send", AtMostOnce: true, Attempts: 5, Redact: true}
	s := newService(t, nil)
	register(t, s, kind)
	if k, _ := s.Kind("test.send"); k.Attempts != 1 {
		t.Fatalf("Attempts = %d, want 1", k.Attempts)
	}
	other, nc := secondProcess(t, s, kind)

	var calls atomic.Int32
	started, release := make(chan struct{}, 9), make(chan struct{})
	h := func(context.Context, *Job) (json.RawMessage, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return json.RawMessage(`{"sent":true}`), nil
	}
	workKind(t, other, "test.send", h)
	rec := submit(t, s, "test.send", "hello")
	<-started
	nc.Close() // the process is gone: no answer, no sign of life

	workKind(t, s, "test.send", h)
	done := waitState(t, s, rec.ID, StateFailed)
	wantInterrupted(t, done)
	if string(done.Payload) != "{}" {
		t.Errorf("the payload is kept: %s", done.Payload)
	}
	close(release)
	time.Sleep(700 * time.Millisecond) // two waits more
	if n := calls.Load(); n != 1 {
		t.Fatalf("the handler was called %d times", n)
	}
	done, err := s.Get(ctx(t), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantInterrupted(t, done)
}

// A job still queued when its service stopped was not started, and runs
// once there is a worker again.
func TestAQueuedJobOfSuchAKindRunsAfterARestart(t *testing.T) {
	kind := Kind{Name: "test.send", AtMostOnce: true}
	s := newService(t, nil)
	register(t, s, kind)
	other, nc := secondProcess(t, s, kind)
	rec := submit(t, other, "test.send", "hello")
	other.Close()
	nc.Close()

	var calls atomic.Int32
	workKind(t, s, "test.send", func(context.Context, *Job) (json.RawMessage, error) {
		calls.Add(1)
		return nil, nil
	})
	done := waitState(t, s, rec.ID, StateSucceeded)
	if calls.Load() != 1 || done.Attempts != 1 || done.Outcome != "succeeded" {
		t.Fatalf("calls %d, record %+v", calls.Load(), done)
	}
}

// A handler's error is not retried, and stays a failure and no
// interruption.
func TestAnErrorOfSuchAKindIsNotRetried(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true})
	var calls atomic.Int32
	workKind(t, s, "test.send", func(_ context.Context, j *Job) (json.RawMessage, error) {
		calls.Add(1)
		var p struct{ Say string }
		_ = j.Decode(&p)
		if p.Say == "coded" {
			return nil, Fail(502, errors.New("not sent"))
		}
		return nil, errors.New("no")
	})
	for say, code := range map[string]int{"plain": 0, "coded": 502} {
		done := waitState(t, s, submit(t, s, "test.send", say).ID, StateFailed)
		if done.Outcome != "failed" || done.Code != code || done.Attempts != 1 {
			t.Errorf("%s: %+v", say, done)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 2 {
		t.Errorf("%d calls for two jobs", calls.Load())
	}
}

// A Stop that runs out of time ends the handler's context: the run is
// interrupted, and no other worker starts it.
func TestAStopThatRunsOutInterruptsTheRun(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true})
	var calls atomic.Int32
	started := make(chan struct{}, 9)
	h := func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		calls.Add(1)
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	w := workKind(t, s, "test.send", h)
	rec := submit(t, s, "test.send", "x")
	<-started
	c, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_ = w.Stop(c)
	workKind(t, s, "test.send", h)
	wantInterrupted(t, waitState(t, s, rec.ID, StateFailed))
	time.Sleep(500 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("%d calls", calls.Load())
	}
}

// The other two places that end a running job: deliveries that ran out,
// and the sweep past the deadline. A kind that is not AtMostOnce fails as
// before.
func TestARunningJobEndsInterruptedWhoeverEndsIt(t *testing.T) {
	clk := &clock{}
	s := newService(t, clk)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true, Inline: true})
	register(t, s, Kind{Name: "test.other", Inline: true})
	running := func(kind string) string {
		rec := submit(t, s, kind, "x")
		if _, err := s.Start(ctx(t), rec.ID); err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	get := func(id string) *Record {
		rec, err := s.Get(ctx(t), id)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	ranOut := func(kind, id string) *Record {
		k, _ := s.Kind(kind)
		s.ranOut(ctx(t), k, id)
		return get(id)
	}
	wantInterrupted(t, ranOut("test.send", running("test.send")))
	if rec := ranOut("test.other", running("test.other")); rec.State != StateFailed || rec.Outcome != "failed" {
		t.Errorf("another kind: %+v", rec)
	}
	if rec := ranOut("test.send", submit(t, s, "test.send", "x").ID); rec.State != StateFailed || rec.Outcome != "failed" {
		t.Errorf("one that never started: %+v", rec)
	}

	swept, other := running("test.send"), running("test.other")
	clk.advance(DefaultDeadline + 2*runGrace)
	s.Sweep(ctx(t))
	wantInterrupted(t, get(swept))
	if rec := get(other); rec.State != StateFailed || rec.Outcome != "failed" || rec.Code != 504 {
		t.Errorf("another kind: %+v", rec)
	}
}

// A job queued twice, by the reconciler once its message id has left the
// stream's window, is run once, and the second message does not end the
// run that goes on.
func TestASecondMessageDoesNotInterruptTheRun(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true})
	var calls atomic.Int32
	started, release := make(chan struct{}, 9), make(chan struct{})
	workKind(t, s, "test.send", func(context.Context, *Job) (json.RawMessage, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return nil, nil
	})
	rec := submit(t, s, "test.send", "x")
	<-started
	js, err := jetstream.New(s.nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx(t), RunPrefix+"test.send", []byte(rec.ID)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if cur, _ := s.Get(ctx(t), rec.ID); cur.State != StateRunning {
		t.Fatalf("state %q while the run goes on", cur.State)
	}
	close(release)
	waitState(t, s, rec.ID, StateSucceeded)
	if calls.Load() != 1 {
		t.Fatalf("%d calls", calls.Load())
	}
}

// A job an attempt of which failed before its kind became AtMostOnce is
// queued, and was started: it is not started again.
func TestAJobStartedBeforeItsKindWasSuchIsNotStartedAgain(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.send", Attempts: 5})
	var calls atomic.Int32
	h := func(context.Context, *Job) (json.RawMessage, error) {
		calls.Add(1)
		return nil, errors.New("no")
	}
	w, err := s.Work(context.Background(), "test.send", WorkerConfig{Backoff: []time.Duration{2 * time.Second}}, h)
	if err != nil {
		t.Fatal(err)
	}
	rec := submit(t, s, "test.send", "x")
	for calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if err := w.Stop(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Get(ctx(t), rec.ID); cur.State != StateQueued || cur.Attempts != 1 {
		t.Fatalf("after a failed attempt: %+v", cur)
	}
	register(t, s, Kind{Name: "test.send", AtMostOnce: true})
	workKind(t, s, "test.send", h)
	wantInterrupted(t, waitState(t, s, rec.ID, StateFailed))
	if calls.Load() != 1 {
		t.Fatalf("%d calls", calls.Load())
	}
}

// The sweep of a process that did not register the kind cannot tell that
// it is not AtMostOnce, and never says that the job failed and no more.
func TestTheSweepOfAProcessWithoutTheKindSaysInterrupted(t *testing.T) {
	clk := &clock{}
	s := newService(t, clk)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true, Inline: true})
	rec := submit(t, s, "test.send", "x")
	if _, err := s.Start(ctx(t), rec.ID); err != nil {
		t.Fatal(err)
	}
	other, _ := secondProcess(t, s)
	other.now = func() time.Time { return time.Now().Add(DefaultDeadline + 2*runGrace) }
	other.Sweep(ctx(t))
	done, err := s.Get(ctx(t), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantInterrupted(t, done)
}

// A cancel that comes too late does not hide that the run took effect.
func TestACancelThatComesTooLateDoesNotHideTheEffect(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.send", AtMostOnce: true})
	started := make(chan struct{}, 9)
	workKind(t, s, "test.send", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		started <- struct{}{}
		<-ctx.Done()
		var p struct{ Say string }
		_ = j.Decode(&p)
		if p.Say == "sent" {
			return json.RawMessage(`{"sent":true}`), nil
		}
		return nil, ctx.Err()
	})
	for say, want := range map[string]State{"sent": StateSucceeded, "stopped": StateCancelled} {
		rec := submit(t, s, "test.send", say)
		<-started
		if _, err := s.Cancel(ctx(t), rec.ID, "u"); err != nil {
			t.Fatal(err)
		}
		waitState(t, s, rec.ID, want)
	}
}
