package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog"
)

func startServer(t *testing.T) *nats.Conn {
	t.Helper()
	srv, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true, JetStream: true, StoreDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("nats server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

func quiet() *logger.Logger {
	l := logger.NewLogger("platform", "jobs_test")
	l.SetLevel(zerolog.Disabled)
	return l
}

// clock is a settable time for expiry tests.
type clock struct {
	mu  sync.Mutex
	off time.Duration
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.off)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.off += d
	c.mu.Unlock()
}

func newService(t *testing.T, clk *clock) *Service {
	t.Helper()
	cfg := Config{Logger: quiet(), SweepEvery: time.Hour, ReconcileEvery: time.Hour}
	if clk != nil {
		cfg.Now = clk.now
	}
	s, err := New(ctx(t), startServer(t), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func describe(p json.RawMessage) (string, error) {
	var v struct {
		Say string `json:"say"`
	}
	if err := json.Unmarshal(p, &v); err != nil {
		return "", err
	}
	if v.Say == "refuse" {
		return "", errors.New("refused by the kind")
	}
	return "Say " + v.Say, nil
}

func register(t *testing.T, s *Service, k Kind) {
	t.Helper()
	if k.Describe == nil {
		k.Describe = describe
	}
	if err := s.Register(k); err != nil {
		t.Fatalf("Register: %v", err)
	}
}

func work(t *testing.T, s *Service, kind string, h Handler) {
	t.Helper()
	w, err := s.Work(ctx(t), kind, WorkerConfig{Backoff: []time.Duration{10 * time.Millisecond}}, h)
	if err != nil {
		t.Fatalf("Work: %v", err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.Stop(c)
	})
}

func waitState(t *testing.T, s *Service, id string, want State) *Record {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		rec, err := s.Get(ctx(t), id)
		if err == nil && rec.State == want {
			return rec
		}
		if time.Now().After(deadline) {
			got := State("")
			if rec != nil {
				got = rec.State
			}
			t.Fatalf("job %s: state %q, want %q", id, got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func submit(t *testing.T, s *Service, kind, say string) *Record {
	t.Helper()
	rec, err := s.Submit(ctx(t), Request{Kind: kind, Payload: json.RawMessage(`{"say":"` + say + `"}`), Requester: "U1", Origin: "test"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	return rec
}

func TestAJobRunsAndKeepsItsResultAndProgress(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.echo"})
	work(t, s, "test.echo", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		var p struct{ Say string }
		_ = j.Decode(&p)
		j.Progress(50, "half way")
		return json.RawMessage(`{"said":"` + p.Say + `"}`), nil
	})
	rec := submit(t, s, "test.echo", "hello")
	if rec.State != StateQueued || rec.Summary != "Say hello" || rec.Deadline == nil {
		t.Fatalf("submitted %+v", rec)
	}
	done := waitState(t, s, rec.ID, StateSucceeded)
	if string(done.Result) != `{"said":"hello"}` || done.Attempts != 1 || done.Outcome != "succeeded" || done.EndedAt == nil {
		t.Fatalf("done %+v", done)
	}
	if done.Progress == nil || done.Progress.Percent != 100 || done.Progress.Note != "half way" {
		t.Fatalf("progress %+v", done.Progress)
	}
}

func TestAnApprovalWaitsRunsOnApproveAndOnlyOnce(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true, Wait: time.Hour})
	var runs atomic.Int32
	work(t, s, "test.write", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		runs.Add(1)
		return nil, nil
	})
	rec := submit(t, s, "test.write", "x")
	if rec.State != StateAwaitingApproval || rec.ExpiresAt == nil {
		t.Fatalf("submitted %+v", rec)
	}
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("ran before a decision")
	}
	d, err := s.Decide(ctx(t), rec.ID, Decision{Approved: true, By: "ADMIN", Via: "console"})
	if err != nil || d.State != StateQueued || d.Decision == nil || d.Decision.By != "ADMIN" {
		t.Fatalf("Decide: %+v %v", d, err)
	}
	if _, err := s.Decide(ctx(t), rec.ID, Decision{Approved: false, By: "OTHER"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second decision: %v, want ErrConflict", err)
	}
	waitState(t, s, rec.ID, StateSucceeded)
	if runs.Load() != 1 {
		t.Fatalf("ran %d times", runs.Load())
	}
}

func TestARejectedJobNeverRuns(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true})
	rec := submit(t, s, "test.write", "x")
	out, err := s.Decide(ctx(t), rec.ID, Decision{Approved: false, By: "ADMIN", Reason: "not now"})
	if err != nil || out.State != StateRejected || out.Outcome != "rejected" || out.Decision.Reason != "not now" {
		t.Fatalf("reject: %+v %v", out, err)
	}
}

func TestADecisionAfterTheWaitExpiresTheJob(t *testing.T) {
	clk := &clock{}
	s := newService(t, clk)
	register(t, s, Kind{Name: "test.write", Approval: true, Wait: time.Minute})
	rec := submit(t, s, "test.write", "x")
	clk.advance(2 * time.Minute)
	out, err := s.Decide(ctx(t), rec.ID, Decision{Approved: true, By: "ADMIN"})
	if !errors.Is(err, ErrExpired) || out.State != StateExpired || out.Decision != nil {
		t.Fatalf("late decision: %+v %v", out, err)
	}
}

func TestTheSweeperExpiresAWaitingApproval(t *testing.T) {
	clk := &clock{}
	s := newService(t, clk)
	register(t, s, Kind{Name: "test.write", Approval: true, Wait: time.Minute})
	rec := submit(t, s, "test.write", "x")
	s.Sweep(ctx(t))
	if got, _ := s.Get(ctx(t), rec.ID); got.State != StateAwaitingApproval {
		t.Fatalf("swept early: %s", got.State)
	}
	clk.advance(2 * time.Minute)
	s.Sweep(ctx(t))
	if got, _ := s.Get(ctx(t), rec.ID); got.State != StateExpired {
		t.Fatalf("not swept: %s", got.State)
	}
}

func TestTheSameKeyAnswersTheSameJob(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true})
	req := Request{Kind: "test.write", Payload: json.RawMessage(`{"say":"x"}`), Requester: "U1", Key: "k1"}
	a, err := s.Submit(ctx(t), req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Submit(ctx(t), req)
	if err != nil || b.ID != a.ID {
		t.Fatalf("second submit: %v %v", b, err)
	}
	req.Requester = "U2"
	c, err := s.Submit(ctx(t), req)
	if err != nil || c.ID == a.ID {
		t.Fatalf("another requester got the same job: %v", err)
	}
}

func TestSubmitRefusesWhatTheKindRefuses(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.echo"})
	cases := []struct {
		kind, payload string
		want          error
	}{
		{"test.none", `{}`, ErrUnknownKind},
		{"test.echo", `[1]`, ErrInvalidPayload},
		{"test.echo", `{"say":"refuse"}`, ErrInvalidPayload},
		{"test.echo", `{"say":"` + strings.Repeat("a", MaxPayload) + `"}`, ErrTooLarge},
	}
	for _, c := range cases {
		_, err := s.Submit(ctx(t), Request{Kind: c.kind, Payload: json.RawMessage(c.payload), Requester: "U1"})
		if !errors.Is(err, c.want) {
			t.Errorf("%s %.20s: %v, want %v", c.kind, c.payload, err, c.want)
		}
	}
}

func TestACancelReachesTheRunningHandler(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.slow"})
	started := make(chan struct{})
	work(t, s, "test.slow", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	rec := submit(t, s, "test.slow", "x")
	<-started
	waitState(t, s, rec.ID, StateRunning)
	if _, err := s.Cancel(ctx(t), rec.ID, "U1"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	out := waitState(t, s, rec.ID, StateCancelled)
	if out.Cancel == nil || out.Cancel.By != "U1" {
		t.Fatalf("cancel %+v", out.Cancel)
	}
	if _, err := s.Cancel(ctx(t), rec.ID, "U1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancel of a finished job: %v", err)
	}
}

func TestAWaitingJobIsCancelledAtOnce(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true})
	rec := submit(t, s, "test.write", "x")
	out, err := s.Cancel(ctx(t), rec.ID, "U1")
	if err != nil || out.State != StateCancelled {
		t.Fatalf("cancel: %+v %v", out, err)
	}
}

func TestAFailureIsRetriedThenSucceeds(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.flaky", Attempts: 3})
	var n atomic.Int32
	work(t, s, "test.flaky", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		if n.Add(1) < 3 {
			return nil, errors.New("not yet")
		}
		return nil, nil
	})
	rec := submit(t, s, "test.flaky", "x")
	out := waitState(t, s, rec.ID, StateSucceeded)
	if out.Attempts != 3 {
		t.Fatalf("attempts %d", out.Attempts)
	}
}

func TestAFailureKeepsItsCodeAndNeverItsText(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.fail", Attempts: 3})
	var n atomic.Int32
	var logged string
	w, err := s.Work(ctx(t), "test.fail", WorkerConfig{OnError: func(id string, err error) { logged = err.Error() }},
		func(ctx context.Context, j *Job) (json.RawMessage, error) {
			n.Add(1)
			return nil, Fail(409, errors.New("secret path /home/someone/notes"))
		})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Stop(context.Background()) }()
	rec := submit(t, s, "test.fail", "x")
	out := waitState(t, s, rec.ID, StateFailed)
	if out.Code != 409 || n.Load() != 1 {
		t.Fatalf("code %d after %d runs", out.Code, n.Load())
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "secret") {
		t.Fatalf("the record holds the error's text: %s", b)
	}
	if !strings.Contains(logged, "secret") {
		t.Fatal("OnError did not receive the error")
	}
}

func TestAPanicFailsTheJobAndNotTheWorker(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.panic"})
	work(t, s, "test.panic", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		var p struct{ Say string }
		_ = j.Decode(&p)
		if p.Say == "boom" {
			panic("boom")
		}
		return nil, nil
	})
	a := submit(t, s, "test.panic", "boom")
	waitState(t, s, a.ID, StateFailed)
	b := submit(t, s, "test.panic", "fine")
	waitState(t, s, b.ID, StateSucceeded)
}

func TestARunPastItsTimeoutFails(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.slow", Timeout: 100 * time.Millisecond})
	work(t, s, "test.slow", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	rec := submit(t, s, "test.slow", "x")
	out := waitState(t, s, rec.ID, StateFailed)
	if out.Code != 504 {
		t.Fatalf("code %d", out.Code)
	}
}

func TestListIsNewestFirstAndPages(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true})
	register(t, s, Kind{Name: "test.other", Approval: true})
	var ids []string
	for i := range 5 {
		kind := "test.write"
		if i == 2 {
			kind = "test.other"
		}
		ids = append(ids, submit(t, s, kind, "x").ID)
		time.Sleep(2 * time.Millisecond)
	}
	p, err := s.List(ctx(t), Filter{Limit: 2})
	if err != nil || len(p.Jobs) != 2 || p.Jobs[0].ID != ids[4] || p.Jobs[1].ID != ids[3] || p.Next != ids[3] {
		t.Fatalf("page 1: %+v %v", p, err)
	}
	p2, _ := s.List(ctx(t), Filter{Limit: 2, Before: p.Next})
	if len(p2.Jobs) != 2 || p2.Jobs[0].ID != ids[2] {
		t.Fatalf("page 2: %+v", p2)
	}
	k, _ := s.List(ctx(t), Filter{Kinds: []string{"test.other"}})
	if len(k.Jobs) != 1 || k.Jobs[0].ID != ids[2] {
		t.Fatalf("by kind: %+v", k)
	}
	none, _ := s.List(ctx(t), Filter{Requester: "U9"})
	if len(none.Jobs) != 0 {
		t.Fatalf("by requester: %+v", none)
	}
}

func TestAnUnknownIDIsNotFound(t *testing.T) {
	s := newService(t, nil)
	for _, id := range []string{"nope", "01ARZ3NDEKTSV4RRFFQ69G5FAV"} {
		if _, err := s.Get(ctx(t), id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestTheReconcilerFindsAQueuedJob(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.echo"})
	rec := submit(t, s, "test.echo", "x")
	items, err := s.outstanding(ctx(t))
	if err != nil || len(items) != 1 || items[0].MsgID != rec.ID || items[0].Subject != "jobs.run.test.echo" {
		t.Fatalf("outstanding: %+v %v", items, err)
	}
}

func TestAnInlineJobIsRunByItsOwnProcess(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.inline", Approval: true, Inline: true})
	rec := submit(t, s, "test.inline", "x")
	if items, _ := s.outstanding(ctx(t)); len(items) != 0 {
		t.Fatalf("an inline job awaiting approval is outstanding: %+v", items)
	}
	if _, err := s.Decide(ctx(t), rec.ID, Decision{Approved: true, By: "U1"}); err != nil {
		t.Fatal(err)
	}
	if items, _ := s.outstanding(ctx(t)); len(items) != 0 {
		t.Fatalf("a queued inline job is published: %+v", items)
	}
	if _, err := s.Finish(ctx(t), rec.ID, nil, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("finish before start: %v", err)
	}
	if r, err := s.Start(ctx(t), rec.ID); err != nil || r.State != StateRunning || r.Attempts != 1 {
		t.Fatalf("start: %+v %v", r, err)
	}
	out, err := s.Finish(ctx(t), rec.ID, nil, Fail(403, errors.New("refused")))
	if err != nil || out.State != StateFailed || out.Code != 403 {
		t.Fatalf("finish: %+v %v", out, err)
	}
}

func TestARedactedJobKeepsNoPayloadOnceItEnds(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.private", Approval: true, Redact: true, RedactedSummary: "A note"})
	for _, end := range []func(id string) (*Record, error){
		func(id string) (*Record, error) { return s.Decide(ctx(t), id, Decision{Approved: false, By: "U1"}) },
		func(id string) (*Record, error) { return s.Cancel(ctx(t), id, "U1") },
		func(id string) (*Record, error) { return s.Expire(ctx(t), id) },
	} {
		rec := submit(t, s, "test.private", "my private text")
		if !strings.Contains(string(rec.Payload), "private text") {
			t.Fatal("the payload is not kept while the job waits")
		}
		out, err := end(rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if string(out.Payload) != "{}" || out.Summary != "A note" {
			t.Fatalf("after %s: payload %s, summary %q", out.State, out.Payload, out.Summary)
		}
		// The bucket keeps no earlier revision that holds it.
		hist, err := s.kv.kv.History(ctx(t), recordKey(rec.ID))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range hist {
			if strings.Contains(string(e.Value()), "private text") {
				t.Fatalf("after %s, revision %d holds the payload: %s", out.State, e.Revision(), e.Value())
			}
		}
	}
}

func TestWaitSeesADecision(t *testing.T) {
	s := newService(t, nil)
	register(t, s, Kind{Name: "test.write", Approval: true, Inline: true})
	rec := submit(t, s, "test.write", "x")
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = s.Decide(context.Background(), rec.ID, Decision{Approved: true, By: "U1"})
	}()
	c, cancel := context.WithTimeout(ctx(t), 5*time.Second)
	defer cancel()
	out, err := s.Wait(c, rec.ID, func(r *Record) bool { return r.Decision != nil })
	if err != nil || out.State != StateQueued {
		t.Fatalf("wait: %+v %v", out, err)
	}
}
