package workqueue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// fast is a consumer config with short timings for tests.
func fast(name string) ConsumerConfig {
	return ConsumerConfig{
		Name:      name,
		Subject:   "work." + name,
		AckWait:   time.Second,
		Backoff:   []time.Duration{100 * time.Millisecond},
		FetchWait: 200 * time.Millisecond,
	}
}

// recorder keeps every delivery and failure a test sees.
type recorder struct {
	mu       sync.Mutex
	calls    []Message
	failures []Failure
}

func (r *recorder) add(m Message) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, m)
	return len(r.calls)
}

func (r *recorder) onFailed(_ context.Context, f Failure) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, f)
}

func (r *recorder) counts() (calls, failures int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls), len(r.failures)
}

func (r *recorder) snapshot() ([]Message, []Failure) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Message(nil), r.calls...), append([]Failure(nil), r.failures...)
}

func publish(t *testing.T, q *Queue, subject, id, data string) {
	t.Helper()
	dup, err := q.Publish(testContext(t), Item{Subject: subject, MsgID: id, Data: []byte(data)})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if dup {
		t.Fatalf("Publish %s: unexpected duplicate", id)
	}
}

func TestAck(t *testing.T) {
	q := newQueue(t)
	var r recorder
	c, err := q.Consume(testContext(t), fast("ack"), func(_ context.Context, m Message) error {
		r.add(m)
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	publish(t, q, "work.ack", "a-1", "hello")
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 1 })

	calls, _ := r.snapshot()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	m := calls[0]
	if m.Subject != "work.ack" || m.MsgID != "a-1" || string(m.Data) != "hello" || m.Attempt != 1 || m.Published.IsZero() {
		t.Fatalf("message = %+v", m)
	}
	if n := streamMsgs(t, q); n != 0 {
		t.Fatalf("stream holds %d messages after ack, want 0", n)
	}
	st, err := c.Stats(testContext(t))
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st != (Stats{Completed: 1}) {
		t.Fatalf("stats = %+v", st)
	}
}

func TestRetryWithBackoff(t *testing.T) {
	q := newQueue(t)
	var r recorder
	var times []time.Time
	var mu sync.Mutex
	cfg := fast("retry")
	cfg.Backoff = []time.Duration{200 * time.Millisecond, 400 * time.Millisecond}
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		if r.add(m) < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	publish(t, q, "work.retry", "r-1", "x")
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 1 })

	calls, failures := r.snapshot()
	if len(calls) != 3 || len(failures) != 0 {
		t.Fatalf("calls = %d, failures = %d; want 3, 0", len(calls), len(failures))
	}
	for i, m := range calls {
		if m.Attempt != i+1 {
			t.Fatalf("call %d attempt = %d", i, m.Attempt)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if d := times[1].Sub(times[0]); d < 180*time.Millisecond {
		t.Fatalf("first retry after %v, want at least 200ms", d)
	}
	if d := times[2].Sub(times[1]); d < 380*time.Millisecond {
		t.Fatalf("second retry after %v, want at least 400ms", d)
	}
}

func TestPermanentFailure(t *testing.T) {
	q := newQueue(t)
	var r recorder
	cfg := fast("perm")
	cfg.OnFailed = r.onFailed
	cause := errors.New("bad input")
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		r.add(m)
		return fmt.Errorf("decode: %w", Permanent(cause))
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	publish(t, q, "work.perm", "p-1", "x")
	eventually(t, 5*time.Second, "failure", func() bool { _, f := r.counts(); return f == 1 })
	// Longer than a backoff and an ack wait: nothing more may arrive.
	time.Sleep(1500 * time.Millisecond)

	calls, failures := r.snapshot()
	if len(calls) != 1 || len(failures) != 1 {
		t.Fatalf("calls = %d, failures = %d; want 1, 1", len(calls), len(failures))
	}
	f := failures[0]
	if !f.Permanent || !errors.Is(f.Err, cause) || f.MsgID != "p-1" || f.Attempt != 1 || string(f.Data) != "x" {
		t.Fatalf("failure = %+v", f)
	}
	if n := streamMsgs(t, q); n != 0 {
		t.Fatalf("stream holds %d messages after a permanent failure, want 0", n)
	}
	if got := c.failed.Load(); got != 1 {
		t.Fatalf("failed = %d", got)
	}
}

func TestMaxDeliveries(t *testing.T) {
	q := newQueue(t)
	var r recorder
	cfg := fast("max")
	cfg.MaxDeliveries = 3
	cfg.Backoff = []time.Duration{50 * time.Millisecond}
	cfg.OnFailed = r.onFailed
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		r.add(m)
		return errors.New("still broken")
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	publish(t, q, "work.max", "m-1", "x")
	eventually(t, 5*time.Second, "failure", func() bool { _, f := r.counts(); return f == 1 })
	time.Sleep(1500 * time.Millisecond)

	calls, failures := r.snapshot()
	if len(calls) != 3 || len(failures) != 1 {
		t.Fatalf("calls = %d, failures = %d; want 3, 1", len(calls), len(failures))
	}
	f := failures[0]
	if f.Permanent || f.Attempt != 3 || f.Err == nil || f.Err.Error() != "still broken" {
		t.Fatalf("failure = %+v", f)
	}
	if n := streamMsgs(t, q); n != 0 {
		t.Fatalf("stream holds %d messages after failing, want 0", n)
	}
	st, err := c.Stats(testContext(t))
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.Failed != 1 || st.InProgress != 0 || st.Pending != 0 {
		t.Fatalf("stats = %+v", st)
	}
}

// A last attempt that never answers (its process died) comes back once
// more and is reported as failed without running the handler again.
func TestLastAttemptWithoutAnswer(t *testing.T) {
	q := newQueue(t)
	ctx := testContext(t)
	var r recorder
	cfg := fast("lost")
	cfg.MaxDeliveries = 1
	cfg.AckWait = 300 * time.Millisecond
	// The message comes back well inside one fetch: the delivery that
	// reports it is its last, and must not meet a fetch that just ran out.
	cfg.FetchWait = 5 * time.Second
	cfg.OnFailed = r.onFailed
	handler := func(_ context.Context, m Message) error { r.add(m); return nil }

	// Create the durable, then stop it. Its last fetch leaves its inbox a
	// moment after Stop returns, and until then the server would deliver
	// the message there. What this connection publishes once the
	// subscription is gone reaches the server after the UNSUB.
	nc := q.js.Conn()
	subs := nc.NumSubscriptions()
	c, err := q.Consume(ctx, cfg, handler)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	stopConsumer(t, c)
	eventually(t, 5*time.Second, "the end of the stopped fetch", func() bool { return nc.NumSubscriptions() == subs })

	// A worker takes the only allowed attempt and dies without answering.
	publish(t, q, "work.lost", "l-1", "x")
	raw, err := q.stream.Consumer(ctx, "lost")
	if err != nil {
		t.Fatalf("consumer: %v", err)
	}
	m, err := raw.Next(jetstream.FetchMaxWait(2 * time.Second))
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if md, _ := m.Metadata(); md.NumDelivered != 1 {
		t.Fatalf("delivered %d times", md.NumDelivered)
	}

	c, err = q.Consume(ctx, cfg, handler)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	eventually(t, 5*time.Second, "failure", func() bool { _, f := r.counts(); return f == 1 })

	calls, failures := r.snapshot()
	if len(calls) != 0 {
		t.Fatalf("handler ran %d times, want 0", len(calls))
	}
	if f := failures[0]; !errors.Is(f.Err, ErrExhausted) || f.Attempt != 2 || f.MsgID != "l-1" {
		t.Fatalf("failure = %+v", f)
	}
	// OnFailed runs before the message is removed.
	eventually(t, 5*time.Second, "an empty stream", func() bool { return streamMsgs(t, q) == 0 })
}

func TestHeartbeatKeepsLongWork(t *testing.T) {
	q := newQueue(t)
	var r recorder
	cfg := fast("long")
	cfg.AckWait = 300 * time.Millisecond
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		r.add(m)
		time.Sleep(time.Second) // more than three ack waits
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	publish(t, q, "work.long", "h-1", "x")
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 1 })
	time.Sleep(500 * time.Millisecond)
	if calls, _ := r.counts(); calls != 1 {
		t.Fatalf("handler ran %d times, want 1", calls)
	}
}

func TestDedup(t *testing.T) {
	q := newQueue(t)
	ctx := testContext(t)
	publish(t, q, "work.dedup", "d-1", "first")
	dup, err := q.Publish(ctx, Item{Subject: "work.dedup", MsgID: "d-1", Data: []byte("second")})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !dup {
		t.Fatal("second publish of d-1 not reported as duplicate")
	}
	if _, err := q.Publish(ctx, Item{Subject: "work.dedup", Data: []byte("x")}); !errors.Is(err, ErrNoMsgID) {
		t.Fatalf("publish without id: %v", err)
	}
	if n := streamMsgs(t, q); n != 1 {
		t.Fatalf("stream holds %d messages, want 1", n)
	}

	var r recorder
	c, err := q.Consume(ctx, fast("dedup"), func(_ context.Context, m Message) error { r.add(m); return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 1 })
	time.Sleep(300 * time.Millisecond)
	calls, _ := r.snapshot()
	if len(calls) != 1 || string(calls[0].Data) != "first" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestWaitsForConsumer(t *testing.T) {
	q := newQueue(t)
	for i := range 3 {
		publish(t, q, "work.wait", fmt.Sprintf("w-%d", i), "x")
	}
	time.Sleep(200 * time.Millisecond)
	if n := streamMsgs(t, q); n != 3 {
		t.Fatalf("stream holds %d messages with no consumer, want 3", n)
	}

	var r recorder
	cfg := fast("wait")
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error { r.add(m); return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 3 })
	if n := streamMsgs(t, q); n != 0 {
		t.Fatalf("stream holds %d messages, want 0", n)
	}
}

func TestConcurrencyBound(t *testing.T) {
	q := newQueue(t)
	var running, peak atomic.Int32
	cfg := fast("conc")
	cfg.Concurrency = 2
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		running.Add(-1)
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	for i := range 6 {
		publish(t, q, "work.conc", fmt.Sprintf("c-%d", i), "x")
	}
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 6 })
	if p := peak.Load(); p != 2 {
		t.Fatalf("peak concurrency = %d, want 2", p)
	}
}

func TestReconcilerRepublishesLostWork(t *testing.T) {
	q := newQueue(t)
	ctx := testContext(t)

	// The product's own record of outstanding work. Two items were
	// recorded but their publish was lost (a crash between the commit and
	// the publish); a third was published normally.
	var mu sync.Mutex
	owed := map[string]bool{"k-1": true, "k-2": true, "k-3": true}
	var passes atomic.Int32
	outstanding := func(context.Context) ([]Item, error) {
		passes.Add(1)
		mu.Lock()
		defer mu.Unlock()
		var items []Item
		for id := range owed {
			items = append(items, Item{Subject: "work.rec", MsgID: id, Data: []byte(id)})
		}
		return items, nil
	}
	publish(t, q, "work.rec", "k-3", "k-3")

	var r recorder
	c, err := q.Consume(ctx, fast("rec"), func(_ context.Context, m Message) error {
		r.add(m)
		mu.Lock()
		delete(owed, m.MsgID) // the handler records the work as done
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)

	rec := q.StartReconciler(ctx, outstanding, 50*time.Millisecond)
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 3 })
	eventually(t, 5*time.Second, "more passes", func() bool { return passes.Load() >= 5 })
	rec.Stop()
	time.Sleep(300 * time.Millisecond)

	calls, _ := r.snapshot()
	seen := map[string]int{}
	for _, m := range calls {
		seen[m.MsgID]++
	}
	if len(calls) != 3 || seen["k-1"] != 1 || seen["k-2"] != 1 || seen["k-3"] != 1 {
		t.Fatalf("handled %v, want each of k-1, k-2, k-3 once", seen)
	}

	// Reconcile on its own reports what was new.
	n, err := q.Reconcile(ctx, func(context.Context) ([]Item, error) {
		return []Item{{Subject: "work.rec", MsgID: "k-1"}, {Subject: "work.rec", MsgID: "k-9"}}, nil
	})
	if err != nil || n != 1 {
		t.Fatalf("Reconcile = %d, %v; want 1 (k-1 is inside the duplicate window)", n, err)
	}
	n, err = q.Reconcile(ctx, func(context.Context) ([]Item, error) {
		return []Item{{Subject: "elsewhere.x", MsgID: "e-1"}, {Subject: "work.rec", MsgID: "k-10"}}, nil
	})
	if err == nil || n != 1 {
		t.Fatalf("Reconcile with one bad subject = %d, %v; want 1 and an error", n, err)
	}
}

func TestStopWaitsForHandlers(t *testing.T) {
	q := newQueue(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	cfg := fast("stop")
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error {
		started <- struct{}{}
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	publish(t, q, "work.stop", "s-1", "x")
	<-started

	stopped := make(chan error, 1)
	go func() { stopped <- c.Stop(context.Background()) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a handler was running")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	if c.completed.Load() != 1 {
		t.Fatalf("completed = %d, want 1", c.completed.Load())
	}

	// Nothing is fetched after Stop.
	publish(t, q, "work.stop", "s-2", "x")
	time.Sleep(500 * time.Millisecond)
	if n := streamMsgs(t, q); n != 1 {
		t.Fatalf("stream holds %d messages after Stop, want 1", n)
	}
}

func TestStopDeadlineLeavesWorkForRedelivery(t *testing.T) {
	q := newQueue(t)
	ctx := testContext(t)
	started := make(chan struct{}, 1)
	cfg := fast("abandon")
	c, err := q.Consume(ctx, cfg, func(hctx context.Context, m Message) error {
		started <- struct{}{}
		<-hctx.Done() // works until told to give up
		return hctx.Err()
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	publish(t, q, "work.abandon", "a-1", "x")
	<-started

	sctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := c.Stop(sctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want deadline exceeded", err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("consumer not done after its handler returned")
	}

	var r recorder
	c2, err := q.Consume(ctx, cfg, func(_ context.Context, m Message) error { r.add(m); return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c2)
	eventually(t, 5*time.Second, "redelivery", func() bool { return c2.completed.Load() == 1 })
	calls, _ := r.snapshot()
	if calls[0].MsgID != "a-1" || calls[0].Attempt != 2 {
		t.Fatalf("redelivered %+v", calls[0])
	}
}

func TestContextCancelStops(t *testing.T) {
	q := newQueue(t)
	ctx, cancel := context.WithCancel(context.Background())
	c, err := q.Consume(ctx, fast("cancel"), func(context.Context, Message) error { return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	cancel()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not stop on context cancel")
	}
}

func TestStreamSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	srv := startServer(t, dir)
	nc := connect(t, srv)
	q := openQueue(t, nc)
	publish(t, q, "work.restart", "x-1", "one")
	publish(t, q, "work.restart", "x-2", "two")
	nc.Close()
	srv.Shutdown()
	srv.WaitForShutdown()

	srv = startServer(t, dir)
	q = openQueue(t, connect(t, srv))
	if n := streamMsgs(t, q); n != 2 {
		t.Fatalf("stream holds %d messages after restart, want 2", n)
	}
	// The duplicate window survives too.
	if dup, err := q.Publish(testContext(t), Item{Subject: "work.restart", MsgID: "x-1"}); err != nil || !dup {
		t.Fatalf("republish x-1 after restart = %v, %v; want duplicate", dup, err)
	}

	var r recorder
	c, err := q.Consume(testContext(t), fast("restart"), func(_ context.Context, m Message) error { r.add(m); return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	eventually(t, 5*time.Second, "completion", func() bool { return c.completed.Load() == 2 })
}

func TestNewUpdatesStream(t *testing.T) {
	srv := startServer(t, t.TempDir())
	nc := connect(t, srv)
	ctx := testContext(t)
	cfg := Config{Stream: "WORK", Subjects: []string{"work.>"}, Logger: quietLogger()}
	q, err := New(ctx, nc, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	info, _ := q.stream.Info(ctx)
	if info.Config.Retention != jetstream.WorkQueuePolicy || info.Config.Storage != jetstream.FileStorage ||
		info.Config.Duplicates != DefaultDuplicates {
		t.Fatalf("config = %+v", info.Config)
	}

	// Same config again: nothing changes.
	if _, err := New(ctx, nc, cfg); err != nil {
		t.Fatalf("New again: %v", err)
	}

	cfg.Subjects = []string{"work.>", "more.>"}
	cfg.MaxMsgs = 100
	cfg.MaxAge = time.Hour
	cfg.Duplicates = 2 * time.Hour // capped at MaxAge
	q, err = New(ctx, nc, cfg)
	if err != nil {
		t.Fatalf("New with changes: %v", err)
	}
	info, _ = q.stream.Info(ctx)
	if len(info.Config.Subjects) != 2 || info.Config.MaxMsgs != 100 || info.Config.MaxAge != time.Hour ||
		info.Config.Duplicates != time.Hour {
		t.Fatalf("updated config = %+v", info.Config)
	}

	// A stream of the same name with other retention cannot be adopted.
	js, _ := jetstream.New(nc)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "LIMITS", Subjects: []string{"limits.>"}}); err != nil {
		t.Fatalf("create limits stream: %v", err)
	}
	_, err = New(ctx, nc, Config{Stream: "LIMITS", Subjects: []string{"limits.>"}, Logger: quietLogger()})
	if !errors.Is(err, ErrIncompatibleStream) {
		t.Fatalf("New on a limits stream = %v, want ErrIncompatibleStream", err)
	}
}

// TestStatsConcurrent calls Stats from several goroutines at once; under
// -race it fails if the consumer's cached info is written unguarded.
func TestStatsConcurrent(t *testing.T) {
	q := newQueue(t)
	c, err := q.Consume(testContext(t), fast("stats"), func(context.Context, Message) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer stopConsumer(t, c)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, err := c.Stats(testContext(t)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
