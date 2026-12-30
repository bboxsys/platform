package workqueue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Defaults for ConsumerConfig fields left zero.
const (
	DefaultAckWait       = 30 * time.Second
	DefaultMaxDeliveries = 5
	DefaultFetchWait     = 5 * time.Second
)

// DefaultBackoff is the delay before each retry when ConsumerConfig.Backoff
// is empty: the first retry waits 1s, the second 5s, and so on; the last
// value repeats.
var DefaultBackoff = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute}

// ackTimeout bounds the wait for the server to confirm an acknowledgement.
const ackTimeout = 5 * time.Second

// ErrExhausted is the Failure.Err of an item whose last allowed attempt
// never answered: the handler's process stopped, or the delivery was lost.
var ErrExhausted = errors.New("workqueue: attempts ran out without an answer")

// ConsumerConfig describes one durable consumer on a Queue. Name and Subject
// are required. In a work-queue stream two consumers may not share a
// subject, so use one consumer per kind of work.
type ConsumerConfig struct {
	// Name is the durable consumer name. Every process that consumes with
	// the same name shares the work.
	Name string
	// Subject filters the stream to this consumer's work.
	Subject string
	// Concurrency is how many handlers run at once in this process;
	// zero means 1. Only as many messages are fetched as there are free
	// slots, so none waits in the client while its ack timer runs.
	Concurrency int
	// AckWait is how long the server waits for an answer before it
	// delivers again; zero means DefaultAckWait. While a handler runs the
	// consumer tells the server it is still working every AckWait/3, so
	// long work does not expire.
	AckWait time.Duration
	// MaxDeliveries is how many times an item is attempted before it
	// fails; zero means DefaultMaxDeliveries.
	MaxDeliveries int
	// Backoff is the delay before retry n (n from 1); the last value
	// repeats. Empty means DefaultBackoff.
	Backoff []time.Duration
	// FetchWait is how long one fetch waits for work; zero means
	// DefaultFetchWait.
	FetchWait time.Duration
	// OnFailed is called once an item has failed for good, before it is
	// removed from the stream. It may take longer than AckWait, as a handler
	// may. It may run more than once for the same item if the process stops
	// between the call and the removal: the item comes back every AckWait
	// until it is removed. So record the failure idempotently.
	OnFailed func(ctx context.Context, f Failure)
}

// Message is one delivery handed to a Handler.
type Message struct {
	Subject string
	MsgID   string
	Data    []byte
	// Attempt counts deliveries of this item, from 1. In a Failure it can
	// be past MaxDeliveries, by one for each delivery of the report that
	// was lost and one more.
	Attempt int
	// Published is when the item entered the stream.
	Published time.Time
}

// Failure describes an item given up on.
type Failure struct {
	Message
	// Err is the handler's last error, or ErrExhausted when the last
	// attempt never answered.
	Err error
	// Permanent is true when the handler marked the error with Permanent.
	Permanent bool
}

// Handler does the work of one message. Returning nil acknowledges it. An
// error is retried after the backoff delay until MaxDeliveries; wrap it
// with Permanent to fail the item at once. ctx is cancelled only when a
// Stop runs out of time.
type Handler func(ctx context.Context, m Message) error

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as one a retry cannot fix: the item fails at once and
// is not delivered again. Permanent(nil) is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err was marked with Permanent.
func IsPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

// Stats are a consumer's counts for a status page.
type Stats struct {
	// Pending is the work waiting in the stream, not yet delivered.
	Pending uint64 `json:"pending"`
	// InProgress is the work delivered and not yet answered, including
	// items waiting out a backoff delay before their next attempt.
	InProgress int `json:"in_progress"`
	// Redelivered is how many of those in progress were delivered more
	// than once.
	Redelivered int `json:"redelivered"`
	// Completed and Failed count items this process acknowledged and gave
	// up on since the consumer started.
	Completed uint64 `json:"completed"`
	Failed    uint64 `json:"failed"`
}

// Consumer runs a Handler over one durable consumer until it is stopped.
type Consumer struct {
	q    *Queue
	cons jetstream.Consumer
	cfg  ConsumerConfig
	h    Handler

	stopOnce    sync.Once
	stopCh      chan struct{}
	fetchCtx    context.Context
	fetchCancel context.CancelFunc
	hctx        context.Context // handlers' context; cancelled by a Stop that runs out of time
	hcancel     context.CancelFunc
	wg          sync.WaitGroup
	done        chan struct{}

	completed atomic.Uint64
	failed    atomic.Uint64

	// infoMu serializes Info: nats.go's consumer caches the answer in a
	// field it writes without a lock, so concurrent calls race.
	infoMu sync.Mutex
}

// Consume creates or updates the durable consumer cfg describes and starts
// running h on its messages. Cancelling ctx stops the consumer as Stop
// does, without a deadline; handlers keep ctx's values but not its
// cancellation, so they finish their current item.
func (q *Queue) Consume(ctx context.Context, cfg ConsumerConfig, h Handler) (*Consumer, error) {
	if cfg.Name == "" || cfg.Subject == "" {
		return nil, errors.New("workqueue: consumer name and subject are required")
	}
	if h == nil {
		return nil, errors.New("workqueue: no handler")
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.AckWait <= 0 {
		cfg.AckWait = DefaultAckWait
	}
	if cfg.MaxDeliveries <= 0 {
		cfg.MaxDeliveries = DefaultMaxDeliveries
	}
	if len(cfg.Backoff) == 0 {
		cfg.Backoff = DefaultBackoff
	}
	if cfg.FetchWait <= 0 {
		cfg.FetchWait = DefaultFetchWait
	}
	cons, err := q.stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       cfg.Name,
		FilterSubject: cfg.Subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       cfg.AckWait,
		// No limit at the server: the consumer counts the attempts and fails
		// the item at the first delivery past MaxDeliveries. After its own
		// limit the server neither delivers nor removes a message, so one
		// whose last delivery is lost would stay, and nobody would hear.
		MaxDeliver:    -1,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
	if err != nil {
		return nil, fmt.Errorf("workqueue: consumer %s: %w", cfg.Name, err)
	}
	c := &Consumer{q: q, cons: cons, cfg: cfg, h: h, stopCh: make(chan struct{}), done: make(chan struct{})}
	c.fetchCtx, c.fetchCancel = context.WithCancel(context.Background())
	c.hctx, c.hcancel = context.WithCancel(context.WithoutCancel(ctx))

	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		c.loop()
	}()
	go func() {
		<-loopDone
		c.wg.Wait()
		c.hcancel()
		close(c.done)
	}()
	go func() {
		select {
		case <-ctx.Done():
			c.signalStop()
		case <-c.done:
		}
	}()
	q.log.InfoE().Str("stream", q.name).Str("consumer", cfg.Name).Str("subject", cfg.Subject).
		Int("concurrency", cfg.Concurrency).Msg("workqueue: consuming")
	return c, nil
}

// Name is the durable consumer name.
func (c *Consumer) Name() string { return c.cfg.Name }

// Done is closed once the consumer has stopped and every handler returned.
func (c *Consumer) Done() <-chan struct{} { return c.done }

// Stop stops fetching and waits for running handlers to return. If ctx
// ends first, the handlers' context is cancelled and Stop returns ctx's
// error; their items are delivered again. Messages fetched but not yet
// handled are released at once; anything else not acknowledged is
// delivered again after AckWait, a message the server was sending to the
// last fetch as Stop ended it included. Either way the delivery counts as
// an attempt, although no handler ran.
func (c *Consumer) Stop(ctx context.Context) error {
	c.signalStop()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		c.hcancel()
		return ctx.Err()
	}
}

func (c *Consumer) signalStop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		c.fetchCancel()
	})
}

func (c *Consumer) stopping() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}

// Stats reads the consumer's counts from the server and adds this
// process's own.
func (c *Consumer) Stats(ctx context.Context) (Stats, error) {
	c.infoMu.Lock()
	info, err := c.cons.Info(ctx)
	c.infoMu.Unlock()
	if err != nil {
		return Stats{}, fmt.Errorf("workqueue: consumer %s: %w", c.cfg.Name, err)
	}
	return Stats{
		Pending:     info.NumPending,
		InProgress:  info.NumAckPending,
		Redelivered: info.NumRedelivered,
		Completed:   c.completed.Load(),
		Failed:      c.failed.Load(),
	}, nil
}

// loop fetches as many messages as there are free handler slots and starts
// a handler for each, until stopped.
func (c *Consumer) loop() {
	slots := make(chan struct{}, c.cfg.Concurrency)
	release := func(n int) {
		for range n {
			<-slots
		}
	}
	retry := 100 * time.Millisecond
	for {
		select {
		case slots <- struct{}{}:
		case <-c.stopCh:
			return
		}
		n := 1
	more:
		for n < c.cfg.Concurrency {
			select {
			case slots <- struct{}{}:
				n++
			default:
				break more
			}
		}

		fctx, cancel := context.WithTimeout(c.fetchCtx, c.cfg.FetchWait)
		batch, err := c.cons.Fetch(n, jetstream.FetchContext(fctx))
		if err != nil {
			cancel()
			release(n)
			if c.stopping() {
				return
			}
			c.q.log.WarnE().Str("consumer", c.cfg.Name).Err(err).Msg("workqueue: fetch")
			select {
			case <-time.After(retry):
			case <-c.stopCh:
				return
			}
			retry = min(retry*2, c.cfg.FetchWait)
			continue
		}
		got := 0
		for m := range batch.Messages() {
			if c.stopping() {
				_ = m.Nak() // fetched after Stop: hand it back at once
				continue
			}
			got++
			c.wg.Add(1)
			go func() {
				defer func() {
					<-slots
					c.wg.Done()
				}()
				c.handle(m)
			}()
		}
		cancel()
		release(n - got)
		if err := batch.Error(); err != nil && !errors.Is(err, context.DeadlineExceeded) &&
			!errors.Is(err, context.Canceled) && !c.stopping() {
			c.q.log.WarnE().Str("consumer", c.cfg.Name).Err(err).Msg("workqueue: fetch")
			select {
			case <-time.After(retry):
			case <-c.stopCh:
				return
			}
			retry = min(retry*2, c.cfg.FetchWait)
			continue
		}
		retry = 100 * time.Millisecond
	}
}

func (c *Consumer) handle(m jetstream.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		c.q.log.ErrorE().Str("consumer", c.cfg.Name).Err(err).Msg("workqueue: message metadata")
		_ = m.Nak()
		return
	}
	msg := Message{
		Subject:   m.Subject(),
		MsgID:     m.Headers().Get(jetstream.MsgIDHeader),
		Data:      m.Data(),
		Attempt:   int(meta.NumDelivered),
		Published: meta.Timestamp,
	}
	if msg.Attempt > c.cfg.MaxDeliveries {
		c.fail(m, Failure{Message: msg, Err: ErrExhausted})
		return
	}

	err = c.run(m, msg)
	switch {
	case err == nil:
		actx, cancel := context.WithTimeout(context.Background(), ackTimeout)
		defer cancel()
		if aerr := m.DoubleAck(actx); aerr != nil {
			// The item will be delivered again; handlers are idempotent.
			c.q.log.WarnE().Str("consumer", c.cfg.Name).Str("msgID", msg.MsgID).Err(aerr).Msg("workqueue: ack")
			return
		}
		c.completed.Add(1)
	case c.hctx.Err() != nil:
		_ = m.Nak() // Stop ran out of time: give it to the next worker now
	case IsPermanent(err):
		c.fail(m, Failure{Message: msg, Err: err, Permanent: true})
	case msg.Attempt >= c.cfg.MaxDeliveries:
		c.fail(m, Failure{Message: msg, Err: err})
	default:
		c.q.log.InfoE().Str("consumer", c.cfg.Name).Str("msgID", msg.MsgID).Int("attempt", msg.Attempt).
			Err(err).Msg("workqueue: retrying")
		_ = m.NakWithDelay(c.delay(msg.Attempt))
	}
}

// working tells the server every AckWait/3 that the message is in progress,
// until the function it answers is called.
func (c *Consumer) working(m jetstream.Msg) (stop func()) {
	beat := max(c.cfg.AckWait/3, 10*time.Millisecond)
	ended := make(chan struct{})
	beating := make(chan struct{})
	go func() {
		defer close(beating)
		t := time.NewTicker(beat)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				_ = m.InProgress()
			case <-ended:
				return
			}
		}
	}()
	return func() {
		close(ended)
		<-beating // no progress note after the answer
	}
}

// run calls the handler while telling the server that the work is in
// progress. A panic is an error like any other.
func (c *Consumer) run(m jetstream.Msg, msg Message) (err error) {
	defer c.working(m)()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("workqueue: handler panic: %v", r)
		}
	}()
	return c.h(c.hctx, msg)
}

func (c *Consumer) fail(m jetstream.Msg, f Failure) {
	c.q.log.WarnE().Str("consumer", c.cfg.Name).Str("msgID", f.MsgID).Int("attempt", f.Attempt).
		Bool("permanent", f.Permanent).Err(f.Err).Msg("workqueue: failed")
	if c.cfg.OnFailed != nil {
		func() {
			// With no limit at the server a report longer than AckWait would
			// take one free slot after the other.
			defer c.working(m)()
			defer func() {
				if r := recover(); r != nil {
					c.q.log.ErrorE().Str("consumer", c.cfg.Name).Any("panic", r).Msg("workqueue: OnFailed panic")
				}
			}()
			c.cfg.OnFailed(c.hctx, f)
		}()
	}
	// A fixed reason: the advisory it lands in is no place for error text.
	reason := "max deliveries"
	switch {
	case f.Permanent:
		reason = "permanent error"
	case errors.Is(f.Err, ErrExhausted):
		reason = "no answer"
	}
	_ = m.TermWithReason(reason)
	c.failed.Add(1)
}

func (c *Consumer) delay(attempt int) time.Duration {
	i := min(attempt-1, len(c.cfg.Backoff)-1)
	return c.cfg.Backoff[max(i, 0)]
}
