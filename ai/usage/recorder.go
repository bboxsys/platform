package usage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

const (
	// RecordPrefix is the store key prefix of an instance's own records,
	// followed by the record ID. ULIDs sort by time, so key order is
	// time order.
	RecordPrefix = "ai_usage:"
	// OutboxPrefix is the store key prefix of records that still have to
	// be published.
	OutboxPrefix = "ai_usage_outbox:"
	// OutboxFlushLimit bounds the outbox records published per heartbeat.
	OutboxFlushLimit = 500
	// publishQueue is the capacity of the asynchronous publish channel;
	// a record that does not fit goes to the outbox.
	publishQueue = 256
)

var instancePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// RecorderOptions configures a Recorder.
type RecorderOptions struct {
	// Instance names the AI instance; it is a token of the NATS subjects,
	// so it must match [A-Za-z0-9_-]+. Required. With Local set, Local is
	// asked to reserve it (see Local).
	Instance string
	// Service is the hosting service, when there is one.
	Service string
	// Host is the machine name; empty uses os.Hostname.
	Host string
	// Version is reported in every Heartbeat.
	Version string
	// Store keeps the records and the outbox. Required.
	Store *store.Store
	// Publisher sends records and heartbeats over NATS. With neither a
	// Publisher nor a Local, every record waits in the outbox until a
	// restart with a publisher sends it. A host that is its own collector
	// (Local set, no Publisher) keeps no outbox: Local already has the record.
	Publisher Publisher
	// Local, when set, receives every record and heartbeat in-process.
	Local Local
	// Retention is how long records (and outbox entries) are kept; zero
	// means DefaultRetention.
	Retention time.Duration
	// HeartbeatInterval is the heartbeat period; zero means
	// DefaultHeartbeatInterval.
	HeartbeatInterval time.Duration
	// Provider and Model are the instance's defaults, reported in the
	// Heartbeat.
	Provider string
	Model    string
	// Logger receives operational lines; nil is silent.
	Logger *logger.Logger
}

// Recorder stores, totals, and reports the runs of one AI instance. It
// implements ai.UsageSink. A Recorder records and stores whether or not it
// was started; Start adds the heartbeat and the outbox retry, and Close
// stops them and releases the publishing goroutine.
type Recorder struct {
	opts RecorderOptions
	// usageSubject and heartbeatSubject are where the Publisher sends.
	usageSubject     string
	heartbeatSubject string

	// mu guards the buckets and the record ids, and orders a record's
	// store write against the bound Start's scan takes, so a record is
	// never counted twice or missed.
	mu sync.Mutex
	// buckets are the totals of the records the instance holds, per UTC
	// hour of their At (Unix seconds / 3600). RecordRun adds to them;
	// a bucket goes once every record in it is older than Retention.
	buckets map[int64]*Totals
	// entropy and lastMs make record ids that increase in the order
	// RecordRun takes mu, whatever the clock does.
	entropy io.Reader
	lastMs  uint64
	now     func() time.Time

	// pubMu guards closing pub against concurrent sends.
	pubMu   sync.RWMutex
	pub     chan Record
	pubDone chan struct{}
	closed  bool

	lifeMu    sync.Mutex
	started   bool
	stopped   bool
	startedAt time.Time
	stop      chan struct{}
	loopDone  chan struct{}
}

var _ ai.UsageSink = (*Recorder)(nil)

// NewRecorder validates o, applies the defaults, and starts the goroutine
// that publishes records.
func NewRecorder(o RecorderOptions) (*Recorder, error) {
	if !instancePattern.MatchString(o.Instance) {
		return nil, fmt.Errorf("usage: instance %q must match [A-Za-z0-9_-]+", o.Instance)
	}
	if o.Store == nil {
		return nil, errors.New("usage: store is required")
	}
	if o.Host == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "unknown"
		}
		o.Host = h
	}
	if o.Retention <= 0 {
		o.Retention = DefaultRetention
	}
	if o.HeartbeatInterval <= 0 {
		o.HeartbeatInterval = DefaultHeartbeatInterval
	}
	key := ""
	if o.Publisher != nil {
		key = publisherKey(o.Publisher)
		if key == "" {
			// No key, no subject the collector takes.
			o.Publisher = nil
			if o.Logger != nil {
				o.Logger.WarnE().Str("instance", o.Instance).Msg("usage: the publisher has no public key; records are kept and not published")
			}
		}
	}
	r := &Recorder{
		opts:             o,
		usageSubject:     UsageSubjectFor(o.Instance, key),
		heartbeatSubject: HeartbeatSubjectFor(o.Instance, key),
		pub:              make(chan Record, publishQueue),
		pubDone:          make(chan struct{}),
		stop:             make(chan struct{}),
		buckets:          map[int64]*Totals{},
		entropy:          ulid.Monotonic(rand.Reader, 0),
		now:              time.Now,
	}
	if l, ok := o.Local.(interface{ ReserveInstance(name string) }); ok {
		l.ReserveInstance(o.Instance)
	}
	go r.publishLoop()
	return r, nil
}

// Options returns the options with their defaults applied.
func (r *Recorder) Options() RecorderOptions { return r.opts }

// RecordRun stores a run, adds it to the totals, hands it to Local, and
// queues it for publishing. It never waits on the network: a record that
// cannot be queued goes to the outbox and is retried on the next heartbeat.
// A Local that is a QueuedLocal takes the record without waiting for its
// write.
// It never waits on a scan either: under mu it writes one record and adds
// it to its hour's bucket.
func (r *Recorder) RecordRun(_ context.Context, run ai.RunRecord) {
	rec := Record{
		Instance:  r.opts.Instance,
		Service:   r.opts.Service,
		Host:      r.opts.Host,
		RunRecord: run,
	}
	r.mu.Lock()
	rec.At = r.now().UTC()
	rec.ID = r.newIDLocked(rec.At)
	if err := r.opts.Store.PutOneWithTTL(RecordPrefix+rec.ID, rec, r.opts.Retention); err != nil {
		r.logErr(err, "usage: store record")
	} else {
		addToBucket(r.buckets, rec.At, func(t *Totals) { t.Add(rec) })
	}
	r.mu.Unlock()

	if q, ok := r.opts.Local.(QueuedLocal); ok {
		q.QueueRecord(rec)
	} else if r.opts.Local != nil {
		if err := r.opts.Local.PutRecord(rec); err != nil {
			r.logErr(err, "usage: local record")
		}
	}

	switch {
	case r.opts.Publisher != nil:
		if !r.enqueue(rec) {
			r.toOutbox(rec)
		}
	case r.opts.Local == nil:
		r.toOutbox(rec)
	}
}

// enqueue hands rec to the publishing goroutine without blocking and
// reports whether it was taken.
func (r *Recorder) enqueue(rec Record) bool {
	r.pubMu.RLock()
	defer r.pubMu.RUnlock()
	if r.closed {
		return false
	}
	select {
	case r.pub <- rec:
		return true
	default:
		return false
	}
}

func (r *Recorder) publishLoop() {
	defer close(r.pubDone)
	for rec := range r.pub {
		if err := r.publishRecord(rec); err != nil {
			r.logDebug(err, "usage: publish record; kept in the outbox")
			r.toOutbox(rec)
		}
	}
}

func (r *Recorder) publishRecord(rec Record) error {
	if r.opts.Publisher == nil {
		return errors.New("no publisher")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return r.opts.Publisher.PublishRaw(r.usageSubject, data)
}

func (r *Recorder) toOutbox(rec Record) {
	if err := r.opts.Store.PutOneWithTTL(OutboxPrefix+rec.ID, rec, r.opts.Retention); err != nil {
		r.logErr(err, "usage: store outbox record")
	}
}

// Start loads the totals from the stored records with one scan, sends a
// heartbeat, and then every HeartbeatInterval retries the outbox and sends
// a heartbeat. RecordRun does not wait on the scan. A second call does
// nothing.
func (r *Recorder) Start() {
	r.lifeMu.Lock()
	defer r.lifeMu.Unlock()
	if r.started || r.stopped {
		return
	}
	r.started = true
	r.startedAt = time.Now().UTC()
	r.loopDone = make(chan struct{})
	r.load()
	r.heartbeat()
	go r.loop()
}

func (r *Recorder) loop() {
	defer close(r.loopDone)
	t := time.NewTicker(r.opts.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.flushOutbox()
			r.heartbeat()
		}
	}
}

// Close stops the heartbeat, publishes what is queued, and sends a final
// heartbeat when the Recorder was started. It is idempotent. Records
// arriving after Close are still stored, and wait in the outbox.
func (r *Recorder) Close() error {
	r.lifeMu.Lock()
	if r.stopped {
		r.lifeMu.Unlock()
		return nil
	}
	r.stopped = true
	started := r.started
	close(r.stop)
	r.lifeMu.Unlock()

	if started {
		<-r.loopDone
	}
	r.pubMu.Lock()
	r.closed = true
	close(r.pub)
	r.pubMu.Unlock()
	<-r.pubDone

	if started {
		r.heartbeat()
	}
	return nil
}

// Totals returns the counters of the records the instance holds: the sum
// of the hourly buckets, once those whose records are all older than
// Retention are dropped. It reads no record.
func (r *Recorder) Totals() Totals {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff := r.now().Add(-r.opts.Retention).Unix()
	var t Totals
	for h, b := range r.buckets {
		// The bucket's records are all older than Retention once its hour
		// has ended before the cutoff; they have expired from the store.
		if (h+1)*3600 <= cutoff {
			delete(r.buckets, h)
			continue
		}
		t.merge(*b)
	}
	return t
}

// newIDLocked is the id of a record made at, after every id it made
// before; the caller holds mu.
func (r *Recorder) newIDLocked(at time.Time) string {
	ms := ulid.Timestamp(at)
	if ms < r.lastMs {
		ms = r.lastMs
	}
	id, err := ulid.New(ms, r.entropy)
	if err != nil { // the millisecond's entropy ran out: the next one
		ms++
		r.entropy = ulid.Monotonic(rand.Reader, 0)
		id = ulid.MustNew(ms, r.entropy)
	}
	r.lastMs = ms
	return id.String()
}

// addToBucket applies add to the bucket of the hour of at.
func addToBucket(buckets map[int64]*Totals, at time.Time, add func(*Totals)) {
	h := at.Unix() / 3600
	if at.Unix() < 0 && at.Unix()%3600 != 0 {
		h--
	}
	b := buckets[h]
	if b == nil {
		b = &Totals{}
		buckets[h] = b
	}
	add(b)
}

// recordCounts is what the totals take of a stored Record.
type recordCounts struct {
	At        time.Time `json:"at"`
	Turns     int       `json:"turns"`
	ToolCalls int       `json:"tool_calls"`
	Error     string    `json:"error"`
	Usage     ai.Usage  `json:"usage"`
}

// load builds the buckets from the stored records with one scan, without
// holding mu. Under mu it takes a bound: the last id of the current
// millisecond, after every record already stored, and moves the ids
// RecordRun makes to the next millisecond, so that every record stored
// later is after it (RecordRun makes its id and writes its record under
// mu). It then empties the buckets (what they hold is in the store, below
// the bound), scans the records below the bound, and adds what it found
// to what RecordRun added meanwhile.
func (r *Recorder) load() {
	r.mu.Lock()
	ms := max(ulid.Timestamp(r.now()), r.lastMs)
	var last ulid.ULID
	_ = last.SetTime(ms)
	_ = last.SetEntropy([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	bound := RecordPrefix + last.String()
	r.lastMs = ms + 1
	before := r.buckets
	r.buckets = map[int64]*Totals{}
	r.mu.Unlock()

	scanned := map[int64]*Totals{}
	err := r.opts.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(RecordPrefix)
		// Each value is read once, in place: no copies made ahead.
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Seek([]byte(RecordPrefix)); it.Valid(); it.Next() {
			item := it.Item()
			if string(item.Key()) > bound {
				break
			}
			var c recordCounts
			if err := item.Value(func(v []byte) error { return json.Unmarshal(v, &c) }); err != nil {
				continue // a record that does not decode counts for nothing
			}
			rec := Record{At: c.At, RunRecord: ai.RunRecord{Turns: c.Turns, ToolCalls: c.ToolCalls, Error: c.Error, Usage: c.Usage}}
			addToBucket(scanned, c.At, func(t *Totals) { t.Add(rec) })
		}
		return nil
	})

	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		// Keep what was counted before rather than lose it.
		r.logErr(err, "usage: load records")
		scanned = before
	}
	for h, t := range scanned {
		if b := r.buckets[h]; b != nil {
			b.merge(*t)
		} else {
			r.buckets[h] = t
		}
	}
}

// flushOutbox publishes up to OutboxFlushLimit outbox records, oldest
// first, deleting each one published, and stops at the first failure.
func (r *Recorder) flushOutbox() {
	if r.opts.Publisher == nil {
		return
	}
	var recs []Record
	if err := r.opts.Store.GetWithQuery(&store.Query{Prefix: OutboxPrefix, Limit: OutboxFlushLimit}, &recs); err != nil {
		r.logErr(err, "usage: read outbox")
		return
	}
	for _, rec := range recs {
		if err := r.publishRecord(rec); err != nil {
			r.logDebug(err, "usage: retry outbox")
			return
		}
		if err := r.opts.Store.DeleteOneByKey(OutboxPrefix + rec.ID); err != nil {
			r.logErr(err, "usage: delete outbox record")
		}
	}
}

func (r *Recorder) heartbeat() {
	h := Heartbeat{
		Instance:        r.opts.Instance,
		Service:         r.opts.Service,
		Host:            r.opts.Host,
		Version:         r.opts.Version,
		Provider:        r.opts.Provider,
		Model:           r.opts.Model,
		StartedAt:       r.startedAt,
		At:              time.Now().UTC(),
		IntervalSeconds: int(r.opts.HeartbeatInterval / time.Second),
		Totals:          r.Totals(),
	}
	if h.IntervalSeconds < 1 {
		h.IntervalSeconds = 1
	}
	if r.opts.Publisher != nil {
		data, err := json.Marshal(h)
		if err == nil {
			err = r.opts.Publisher.PublishRaw(r.heartbeatSubject, data)
		}
		if err != nil {
			r.logDebug(err, "usage: publish heartbeat")
		}
	}
	if r.opts.Local != nil {
		if err := r.opts.Local.PutHeartbeat(h); err != nil {
			r.logErr(err, "usage: local heartbeat")
		}
	}
}

// Records returns the stored records at or after since, newest first, at
// most limit of them (limit <= 0 returns all). A zero since returns every
// record still held.
func (r *Recorder) Records(ctx context.Context, since time.Time, limit int) ([]Record, error) {
	lower := RecordPrefix
	if !since.IsZero() {
		var id ulid.ULID
		if err := id.SetTime(ulid.Timestamp(since)); err == nil {
			lower = RecordPrefix + id.String()
		}
	}
	out := []Record{}
	err := r.opts.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Reverse = true
		opts.Prefix = []byte(RecordPrefix)
		it := txn.NewIterator(opts)
		defer it.Close()
		// "~" sorts after every ULID character.
		for it.Seek([]byte(RecordPrefix + "~")); it.Valid(); it.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			item := it.Item()
			if string(item.Key()) < lower {
				break
			}
			var rec Record
			if err := item.Value(func(v []byte) error { return json.Unmarshal(v, &rec) }); err != nil {
				return err
			}
			if !since.IsZero() && rec.At.Before(since) {
				continue
			}
			out = append(out, rec)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
		return nil
	})
	return out, err
}

func (r *Recorder) logErr(err error, msg string) {
	if r.opts.Logger != nil {
		r.opts.Logger.ErrorE().Err(err).Str("instance", r.opts.Instance).Msg(msg)
	}
}

func (r *Recorder) logDebug(err error, msg string) {
	if r.opts.Logger != nil {
		r.opts.Logger.DebugE().Err(err).Str("instance", r.opts.Instance).Msg(msg)
	}
}
