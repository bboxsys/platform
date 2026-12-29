// Package workqueue carries background work on JetStream work-queue
// streams: a message stays in the stream until a consumer acknowledges it,
// waits there while no consumer runs, and is delivered again with backoff
// when a handler fails or stops answering.
//
// The product decides what the work is. This package only knows subjects,
// message ids and bytes.
//
//	q, err := workqueue.New(ctx, nc, workqueue.Config{
//	    Stream:   "MEDIA_WORK",
//	    Subjects: []string{"media.work.>"},
//	})
//	q.Publish(ctx, workqueue.Item{Subject: "media.work.thumb", MsgID: id + ":" + hash, Data: b})
//
//	c, err := q.Consume(ctx, workqueue.ConsumerConfig{
//	    Name:     "thumb",
//	    Subject:  "media.work.thumb",
//	    OnFailed: func(ctx context.Context, f workqueue.Failure) { markFailed(f.MsgID, f.Err) },
//	}, func(ctx context.Context, m workqueue.Message) error {
//	    return render(ctx, m.Data)    // nil acks; workqueue.Permanent(err) gives up at once
//	})
//	defer c.Stop(context.Background())
//
//	r := q.StartReconciler(ctx, outstanding, 5*time.Minute)   // publishes again what the product still owes
//	defer r.Stop()
//
// Publishing carries a message id (Nats-Msg-Id), so JetStream drops a
// second publish of the same id within the stream's duplicate window. That
// is what makes the reconciler safe to run again and again.
package workqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// DefaultDuplicates is the duplicate window when Config.Duplicates is zero.
// It is longer than DefaultReconcileInterval so a reconciler pass does not
// queue an item that is still waiting a second time.
const DefaultDuplicates = 15 * time.Minute

var (
	// ErrNoMsgID is returned by Publish for an item without a message id.
	ErrNoMsgID = errors.New("workqueue: item has no message id")
	// ErrIncompatibleStream is returned by New when a stream of that name
	// exists but is not a work queue on file storage. Such a stream cannot
	// be changed in place.
	ErrIncompatibleStream = errors.New("workqueue: stream exists with another retention or storage")
	// ErrStreamNotReady is returned by New with Config.Existing when the
	// stream is not there, or does not capture a subject of the
	// configuration yet: whoever makes it has to come first. Try again.
	ErrStreamNotReady = errors.New("workqueue: the stream is not there yet, or lacks a subject; another process makes it")
)

// Config describes one work-queue stream. Stream and Subjects are required.
type Config struct {
	// Stream is the JetStream stream name, for example "MEDIA_WORK".
	Stream string
	// Subjects the stream captures; wildcards allowed.
	Subjects []string
	// Duplicates is the window in which a repeated message id is dropped.
	// Zero means DefaultDuplicates. It is capped at MaxAge when that is set.
	Duplicates time.Duration
	// MaxAge, MaxMsgs and MaxBytes bound the stream; zero means no limit.
	// A full stream refuses new messages (Publish returns an error) instead
	// of dropping old work.
	MaxAge   time.Duration
	MaxMsgs  int64
	MaxBytes int64
	// Replicas is the stream's replica count; zero means 1.
	Replicas int
	// Domain is the JetStream domain to address; empty for the local one.
	Domain string
	// Existing opens a stream that another process makes and changes: New
	// then sends no create and no update, and answers ErrStreamNotReady
	// where it finds none. It is for a client that may not change streams
	// (PublishSubjects). The limits of the stream are whatever they are.
	Existing bool
	// Logger defaults to a platform/workqueue logger.
	Logger *logger.Logger
}

// Queue is a work-queue stream: publish work to it, consume work from it.
type Queue struct {
	name   string
	js     jetstream.JetStream
	stream jetstream.Stream
	log    *logger.Logger
}

// Item is one piece of work to publish. MsgID identifies the work, not the
// attempt: publish the same work with the same id (for example a record id
// and a content hash) so JetStream can drop the repeat.
type Item struct {
	Subject string
	MsgID   string
	Data    []byte
}

// New ensures the stream described by cfg exists and returns a Queue on it.
// It is safe to call on every start: a missing stream is created, one whose
// subjects, duplicate window or limits changed is updated, and one that
// already matches is left alone. A stream of that name with another
// retention or storage gives ErrIncompatibleStream. With Config.Existing it
// changes nothing on the server. New starts nothing: a process that only
// makes the stream for others may drop the Queue.
func New(ctx context.Context, nc *nats.Conn, cfg Config) (*Queue, error) {
	if nc == nil {
		return nil, errors.New("workqueue: no NATS connection")
	}
	if cfg.Stream == "" || len(cfg.Subjects) == 0 {
		return nil, errors.New("workqueue: stream name and subjects are required")
	}
	var (
		js  jetstream.JetStream
		err error
	)
	if cfg.Domain != "" {
		js, err = jetstream.NewWithDomain(nc, cfg.Domain)
	} else {
		js, err = jetstream.New(nc)
	}
	if err != nil {
		return nil, fmt.Errorf("workqueue: jetstream: %w", err)
	}
	log := cfg.Logger
	if log == nil {
		log = logger.NewLogger("platform", "workqueue")
	}
	open := ensureStream
	if cfg.Existing {
		open = existingStream
	}
	stream, err := open(ctx, js, streamConfig(cfg))
	if err != nil {
		return nil, err
	}
	return &Queue{name: cfg.Stream, js: js, stream: stream, log: log}, nil
}

// Name is the stream name.
func (q *Queue) Name() string { return q.name }

// Publish adds an item to the stream with its message id. duplicate is true
// when JetStream already had that id within the duplicate window and
// dropped this copy; that is not an error.
func (q *Queue) Publish(ctx context.Context, it Item) (duplicate bool, err error) {
	if it.MsgID == "" {
		return false, ErrNoMsgID
	}
	ack, err := q.js.Publish(ctx, it.Subject, it.Data,
		jetstream.WithMsgID(it.MsgID), jetstream.WithExpectStream(q.name))
	if err != nil {
		return false, fmt.Errorf("workqueue: publish %s: %w", it.Subject, err)
	}
	return ack.Duplicate, nil
}

// streamConfig turns cfg into the stream configuration the server stores,
// with the server's own defaults filled in so it compares equal.
func streamConfig(cfg Config) jetstream.StreamConfig {
	dup := cfg.Duplicates
	if dup <= 0 {
		dup = DefaultDuplicates
	}
	if cfg.MaxAge > 0 && dup > cfg.MaxAge {
		dup = cfg.MaxAge
	}
	limit := func(v int64) int64 {
		if v <= 0 {
			return -1
		}
		return v
	}
	replicas := cfg.Replicas
	if replicas <= 0 {
		replicas = 1
	}
	return jetstream.StreamConfig{
		Name:       cfg.Stream,
		Subjects:   slices.Clone(cfg.Subjects),
		Retention:  jetstream.WorkQueuePolicy,
		Storage:    jetstream.FileStorage,
		Discard:    jetstream.DiscardNew,
		Duplicates: dup,
		MaxAge:     cfg.MaxAge,
		MaxMsgs:    limit(cfg.MaxMsgs),
		MaxBytes:   limit(cfg.MaxBytes),
		Replicas:   replicas,
	}
}

func ensureStream(ctx context.Context, js jetstream.JetStream, want jetstream.StreamConfig) (jetstream.Stream, error) {
	for range 2 {
		s, err := js.Stream(ctx, want.Name)
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			s, err = createStream(ctx, js, want)
			if errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
				continue // created by another process meanwhile; read it again
			}
			if err != nil {
				return nil, fmt.Errorf("workqueue: create stream %s: %w", want.Name, err)
			}
			return s, nil
		}
		if err != nil {
			return nil, fmt.Errorf("workqueue: stream %s: %w", want.Name, err)
		}
		have := s.CachedInfo().Config
		if have.Retention != want.Retention || have.Storage != want.Storage {
			return nil, fmt.Errorf("%w: %s", ErrIncompatibleStream, want.Name)
		}
		if sameStream(have, want) {
			return s, nil
		}
		next := have
		next.Subjects = want.Subjects
		next.Discard = want.Discard
		next.Duplicates = want.Duplicates
		next.MaxAge = want.MaxAge
		next.MaxMsgs = want.MaxMsgs
		next.MaxBytes = want.MaxBytes
		next.Replicas = want.Replicas
		s, err = js.UpdateStream(ctx, next)
		if err != nil {
			return nil, fmt.Errorf("workqueue: update stream %s: %w", want.Name, err)
		}
		return s, nil
	}
	return nil, fmt.Errorf("workqueue: stream %s: created and not found", want.Name)
}

// existingStream opens the stream as it is.
func existingStream(ctx context.Context, js jetstream.JetStream, want jetstream.StreamConfig) (jetstream.Stream, error) {
	s, err := js.Stream(ctx, want.Name)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrStreamNotReady, want.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("workqueue: stream %s: %w", want.Name, err)
	}
	have := s.CachedInfo().Config
	if have.Retention != want.Retention || have.Storage != want.Storage {
		return nil, fmt.Errorf("%w: %s", ErrIncompatibleStream, want.Name)
	}
	for _, subject := range want.Subjects {
		if !slices.ContainsFunc(have.Subjects, func(h string) bool { return covers(h, subject) }) {
			return nil, fmt.Errorf("%w: %s", ErrStreamNotReady, want.Name)
		}
	}
	return s, nil
}

// covers reports whether every subject that matches b matches a.
func covers(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i, t := range as {
		if t == ">" {
			return len(bs) > i
		}
		if i >= len(bs) || bs[i] == ">" || t != "*" && t != bs[i] {
			return false
		}
	}
	return len(as) == len(bs)
}

// PublishSubjects are what a client that opens the queue of cfg with
// Config.Existing publishes to JetStream, and all it needs besides its own
// inbox to hear the answers: the subjects of the work, the stream's info,
// and the consumers of those subjects on that stream with their fetches and
// acknowledgements. With a Domain each subject of the API is there twice:
// the client asks under the domain's prefix, which the server maps onto its
// own.
//
// They leave out every call that makes or changes a stream, on purpose. The
// server holds no stream's configuration to the lists of the client that
// writes it: whoever may update one stream can have it capture any subject
// of the account. DIRECT.GET is left out for the same reason: its answer is
// a stored message as it was written, sent wherever the asker says, the
// JetStream API included. Add neither.
//
// What the subjects do not hold: an answer goes to the reply subject the
// client names. So a client with them can have one of its own messages, or
// an empty one, delivered to any subject of its account, and an empty one
// is how JetStream is asked to delete or purge a stream. So a stream whose
// client is not the host belongs in an account of its own, where there is
// nothing else to reach (admin.EnsureHostAccount).
func PublishSubjects(cfg Config) []string {
	out := slices.Clone(cfg.Subjects)
	ends := []string{"STREAM.INFO." + cfg.Stream, "CONSUMER.INFO." + cfg.Stream + ".*", "CONSUMER.MSG.NEXT." + cfg.Stream + ".*"}
	for _, subject := range cfg.Subjects {
		ends = append(ends, "CONSUMER.CREATE."+cfg.Stream+".*."+subject)
	}
	out = append(out, APISubjects(cfg.Domain, ends...)...)
	return append(out, "$JS.ACK."+cfg.Stream+".>")
}

// APISubjects answers the subjects of the JetStream API with the given
// ends, and with a domain those under its prefix too.
func APISubjects(domain string, ends ...string) []string {
	prefixes := []string{"$JS.API."}
	if domain != "" {
		prefixes = append(prefixes, "$JS."+domain+".API.")
	}
	var out []string
	for _, p := range prefixes {
		for _, end := range ends {
			out = append(out, p+end)
		}
	}
	return out
}

// storeFailed is the JetStream API's code for "error creating store for
// stream".
const storeFailed = 10049

// createWaits are the waits before another try at creating a stream whose
// store could not be made.
var createWaits = []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond}

// createStream creates the stream, and tries again for a little while when
// the server could not make its store. The first time an account uses
// JetStream on a server, the server makes the account's streams directory
// and removes it again; a stream created in that moment fails with the
// store error although nothing is wrong, and the next try succeeds.
func createStream(ctx context.Context, js jetstream.JetStream, want jetstream.StreamConfig) (jetstream.Stream, error) {
	for _, wait := range createWaits {
		s, err := js.CreateStream(ctx, want)
		var api *jetstream.APIError
		if err == nil || !errors.As(err, &api) || api.ErrorCode != storeFailed {
			return s, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
	}
	return js.CreateStream(ctx, want)
}

func sameStream(have, want jetstream.StreamConfig) bool {
	a, b := slices.Clone(have.Subjects), slices.Clone(want.Subjects)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b) &&
		have.Discard == want.Discard &&
		have.Duplicates == want.Duplicates &&
		have.MaxAge == want.MaxAge &&
		have.MaxMsgs == want.MaxMsgs &&
		have.MaxBytes == want.MaxBytes &&
		have.Replicas == want.Replicas
}
