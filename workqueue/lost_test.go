package workqueue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// take is a worker that dies: it takes the next delivery, which has to be
// the nth of its message, and answers nothing.
func take(t *testing.T, raw jetstream.Consumer, nth uint64) {
	t.Helper()
	m, err := raw.Next(jetstream.FetchMaxWait(10 * time.Second))
	if err != nil {
		t.Fatalf("delivery %d: %v", nth, err)
	}
	if md, err := m.Metadata(); err != nil || md.NumDelivered != nth {
		t.Fatalf("delivered %+v, %v; want delivery %d", md, err, nth)
	}
}

// reported waits until the one message of the queue is reported as failed
// without an answer, at a delivery from attempt on, and has left the
// stream; its handler never ran.
func reported(t *testing.T, q *Queue, r *recorder, attempt int) {
	t.Helper()
	eventually(t, 15*time.Second, "failure", func() bool { _, f := r.counts(); return f > 0 })
	eventually(t, 5*time.Second, "an empty stream", func() bool { return streamMsgs(t, q) == 0 })
	calls, failures := r.snapshot()
	if len(calls) != 0 {
		t.Fatalf("handler ran %d times, want 0", len(calls))
	}
	if f := failures[0]; !errors.Is(f.Err, ErrExhausted) || f.Attempt < attempt || f.MsgID != "l-1" {
		t.Fatalf("failure = %+v", f)
	}
}

// The delivery that reports a failure can be lost like any other, more than
// once: the message comes back until its failure is reported and it has
// left the stream.
func TestALostReportOfAFailureComesBack(t *testing.T) {
	q := newQueue(t)
	var r recorder
	cfg := fast("lost")
	cfg.MaxDeliveries = 1
	cfg.AckWait = 300 * time.Millisecond
	cfg.FetchWait = 5 * time.Second
	cfg.OnFailed = r.onFailed
	handler := func(_ context.Context, m Message) error { r.add(m); return nil }

	// The durable as Consume makes it, without a fetch of its own.
	nc := q.js.Conn()
	subs := nc.NumSubscriptions()
	c, err := q.Consume(testContext(t), cfg, handler)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	stopConsumer(t, c)
	eventually(t, 5*time.Second, "the end of the stopped fetch", func() bool { return nc.NumSubscriptions() == subs })

	publish(t, q, "work.lost", "l-1", "x")
	raw, err := q.stream.Consumer(testContext(t), cfg.Name)
	if err != nil {
		t.Fatalf("consumer: %v", err)
	}
	take(t, raw, 1) // the one attempt
	take(t, raw, 2) // the report
	take(t, raw, 3) // and the report again

	c, err = q.Consume(testContext(t), cfg, handler)
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	reported(t, q, &r, 4)
}

// A durable made with a MaxDeliver of one more than the attempts, as this
// package made it once, is taken over with its messages and their counts:
// one whose last delivery there went unanswered comes back and is reported.
// The server drops such a message once a fetch asks for it, so Consume has
// to lift the limit before its first fetch.
func TestADurableWithAMaxDeliverIsTakenOver(t *testing.T) {
	dir := t.TempDir()
	srv := startServer(t, dir)
	nc := connect(t, srv)
	q := openQueue(t, nc)
	var r recorder
	cfg := fast("lost")
	cfg.MaxDeliveries = 1
	cfg.AckWait = 300 * time.Millisecond
	cfg.OnFailed = r.onFailed

	raw, err := q.stream.CreateConsumer(testContext(t), jetstream.ConsumerConfig{
		Durable: cfg.Name, FilterSubject: cfg.Subject, AckPolicy: jetstream.AckExplicitPolicy,
		AckWait: cfg.AckWait, MaxDeliver: cfg.MaxDeliveries + 1, DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		t.Fatalf("durable: %v", err)
	}
	publish(t, q, "work.lost", "l-1", "x")
	take(t, raw, 1)
	take(t, raw, 2)
	nc.Close()
	srv.Shutdown()
	srv.WaitForShutdown()

	q = openQueue(t, connect(t, startServer(t, dir)))
	c, err := q.Consume(testContext(t), cfg, func(_ context.Context, m Message) error { r.add(m); return nil })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	reported(t, q, &r, 3)
}

// A report that takes longer than AckWait runs once, with the handler's own
// error: the message does not come back while it is at work, although there
// are free slots for it.
func TestALongReportOfAFailureRunsOnce(t *testing.T) {
	q := newQueue(t)
	var r recorder
	var ended atomic.Bool
	cfg := fast("slow")
	cfg.MaxDeliveries = 1
	cfg.Concurrency = 3
	cfg.AckWait = 300 * time.Millisecond
	cfg.OnFailed = func(ctx context.Context, f Failure) {
		r.onFailed(ctx, f)
		time.Sleep(4 * cfg.AckWait)
		ended.Store(true)
	}
	cause := errors.New("the cause")
	c, err := q.Consume(testContext(t), cfg, func(context.Context, Message) error { return cause })
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}
	defer stopConsumer(t, c)
	publish(t, q, "work.slow", "s-1", "x")
	eventually(t, 10*time.Second, "an empty stream", func() bool { return ended.Load() && streamMsgs(t, q) == 0 })
	_, failures := r.snapshot()
	if len(failures) != 1 || !errors.Is(failures[0].Err, cause) || failures[0].Attempt != 1 {
		t.Fatalf("failures = %+v, want one with the handler's error", failures)
	}
}
