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
	"strconv"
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
	// HourPrefix is the store key prefix of the totals of the records of
	// one UTC hour (Unix seconds / 3600, in decimal), a JSON Totals the
	// writer updates in the transaction of the records it adds. A key
	// expires with the last record of its hour.
	HourPrefix = "ai_usage_hour:"
	// TotalsVersionKey marks a store whose hour totals count every record
	// it holds; its value is totalsVersion. Start counts a store without it
	// (one written before v0.41.0) once, from its records. The writer
	// writes it again in each commit that stores records, so its version
	// is that of the newest record counted: a record of a later version
	// was stored by a version before v0.41.0 (a downgrade and back), and
	// NewRecorder counts it before the writer runs.
	TotalsVersionKey = "ai_usage_totals_version"
	totalsVersion    = "1"
	// OutboxFlushLimit bounds the outbox records published per heartbeat.
	OutboxFlushLimit = 500
	// publishQueue is the capacity of the asynchronous publish channel;
	// a record that does not fit goes to the outbox.
	publishQueue = 256
	// writeQueue is the capacity of the record writer's queue: RecordRun
	// waits on the store only when it is full. writeBatch is the most
	// records one of the writer's transactions commits.
	writeQueue = 1024
	writeBatch = 256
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
	// (Local set, no Publisher) keeps no outbox: Local already has the
	// record. What waits in the outbox of the Store it was given, from a
	// time when the instance ran in another process than its collector, goes
	// to Local once the Recorder is started.
	Publisher Publisher
	// Local, when set, receives every record and heartbeat in-process. It
	// takes a record it has already as stored (by its ID): one of the outbox
	// can come twice.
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
	// answered is set for an AnsweringPublisher: each record is put in the
	// outbox in the transaction that stores it, and leaves it once its
	// publish was answered, so that an end of the process at any moment
	// leaves what was not.
	answered bool

	// mu guards the buckets, the record ids and the writes in flight.
	mu sync.Mutex
	// commitMu is held across each commit of records and hour totals and
	// the update of inFlight that follows it, so that Start sees, under
	// both locks, exactly which records its read of the hour totals holds.
	commitMu sync.Mutex
	// marked is set, under commitMu once the writer runs, when the store
	// holds TotalsVersionKey and every record is in its hour's totals:
	// from then on each commit of records writes the key again.
	marked bool
	// written is signalled, under mu, each time the writer has committed
	// (or failed) a batch.
	written *sync.Cond
	// seq numbers the records RecordRun makes, in the order of their ids,
	// and the host's writes (Write); inFlight holds those the writer has
	// not committed yet: a record's counts, or nil for a host's write.
	seq      uint64
	inFlight map[uint64]*Record
	// buckets are the totals of the records the instance holds, per UTC
	// hour of their At (Unix seconds / 3600). RecordRun adds to them;
	// a bucket goes once every record in it is older than Retention.
	buckets map[int64]*Totals
	// entropy and lastMs make record ids that increase in the order
	// RecordRun takes mu, whatever the clock does.
	entropy io.Reader
	lastMs  uint64
	now     func() time.Time

	// writeMu guards closing writes against concurrent sends; after
	// Close a record is written by RecordRun itself.
	writeMu      sync.RWMutex
	writes       chan queuedRecord
	writesDone   chan struct{}
	writesClosed bool
	// beforeWrite, when set (tests), runs before each commit of the writer.
	beforeWrite func()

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

// queuedRecord is a record waiting for the writer, with its seq, or a
// host's write (write set).
type queuedRecord struct {
	rec   Record
	seq   uint64
	write *hostWrite
}

// hostWrite is a write of a host's own keys (Write).
type hostWrite struct {
	puts func() []Put
	done func(error)
}

// Put is one key of a host's write: Value is stored under Key, or with
// Delete the key is deleted.
type Put struct {
	Key    string
	Value  []byte
	Delete bool
}

// NewRecorder validates o, applies the defaults, and starts the goroutines
// that store and publish records. Before them it counts the records a
// version before v0.41.0 stored since this one last did (a downgrade and
// back; TotalsVersionKey), if there are any.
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
		answered:         answering(o.Publisher),
		pub:              make(chan Record, publishQueue),
		pubDone:          make(chan struct{}),
		stop:             make(chan struct{}),
		buckets:          map[int64]*Totals{},
		inFlight:         map[uint64]*Record{},
		entropy:          ulid.Monotonic(rand.Reader, 0),
		now:              time.Now,
		writes:           make(chan queuedRecord, writeQueue),
		writesDone:       make(chan struct{}),
	}
	r.written = sync.NewCond(&r.mu)
	// The key and the records are read in one read of the store: a record
	// another Recorder on it commits meanwhile, with the key, is of a later
	// version than the key read here, and is counted already.
	txn := o.Store.DB.NewTransaction(false)
	marked, since, err := totalsVersionOf(txn)
	if err != nil {
		txn.Discard()
		return nil, fmt.Errorf("usage: read the totals version: %w", err)
	}
	r.marked = marked
	if marked {
		// Before the writer runs, which writes the key again.
		if err := r.countLater(txn, since); err != nil {
			r.logErr(err, "usage: count the records of an earlier version")
		}
	}
	txn.Discard()
	if l, ok := o.Local.(interface{ ReserveInstance(name string) }); ok {
		l.ReserveInstance(o.Instance)
	}
	go r.publishLoop()
	go r.writeLoop()
	return r, nil
}

// totalsVersionOf reports whether the store read by txn holds
// TotalsVersionKey, and the version of the store that wrote it last.
func totalsVersionOf(txn *badger.Txn) (marked bool, version uint64, err error) {
	item, err := txn.Get([]byte(TotalsVersionKey))
	if errors.Is(err, badger.ErrKeyNotFound) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return true, item.Version(), nil
}

// Options returns the options with their defaults applied.
func (r *Recorder) Options() RecorderOptions { return r.opts }

// RecordRun stores a run, adds it to the totals, hands it to Local, and
// queues it for publishing. It never waits on the network: a record that
// cannot be queued goes to the outbox and is retried on the next heartbeat.
// A Local that is a QueuedLocal takes the record without waiting for its
// write.
// It waits neither on a scan nor on the store: under mu it makes the
// record's id and adds it to its hour's bucket, and the writer stores it,
// several records a commit. A record the writer cannot store leaves the
// bucket again. Records answers what RecordRun returned from.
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
	r.seq++
	q := queuedRecord{rec: rec, seq: r.seq}
	r.inFlight[q.seq] = &q.rec
	addToBucket(r.buckets, rec.At, func(t *Totals) { t.Add(rec) })
	r.mu.Unlock()
	r.store(q)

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

// Write hands a write of the host's own keys to the writer, which commits
// it with the records it stores, so that the host's request path does not
// wait on the store's commit. When it commits, the writer calls puts for
// the keys to write, and then done with the commit's outcome; both run on
// the writer's goroutine (on the caller's after Close) and must not call
// the Recorder. A host that writes the newest value of a key from puts
// may queue a write per change: puts is called with the commit's lock
// held, so each commit carries the value of its time, and a later commit
// a newer value, after Close too. Flush waits for the writes queued
// before it.
func (r *Recorder) Write(puts func() []Put, done func(error)) {
	r.mu.Lock()
	r.seq++
	q := queuedRecord{seq: r.seq, write: &hostWrite{puts: puts, done: done}}
	r.inFlight[q.seq] = nil
	r.mu.Unlock()
	r.store(q)
}

// Flush waits until every record and write queued before it is stored
// or has failed.
func (r *Recorder) Flush() {
	r.mu.Lock()
	r.waitWrittenLocked(r.seq)
	r.mu.Unlock()
}

// store hands q to the writer, or after Close writes it itself.
func (r *Recorder) store(q queuedRecord) {
	r.writeMu.RLock()
	if !r.writesClosed {
		r.writes <- q
		r.writeMu.RUnlock()
		return
	}
	r.writeMu.RUnlock()
	r.writeRecords([]queuedRecord{q})
}

// writeLoop stores the queued records, as many as are waiting (at most
// writeBatch) in one commit.
func (r *Recorder) writeLoop() {
	defer close(r.writesDone)
	batch := make([]queuedRecord, 0, writeBatch)
	for q := range r.writes {
		batch = append(batch[:0], q)
	more:
		for len(batch) < writeBatch {
			select {
			case q, ok := <-r.writes:
				if !ok {
					break more
				}
				batch = append(batch, q)
			default:
				break more
			}
		}
		r.writeRecords(batch)
	}
}

// writeRecords commits the records of batch with their hours' totals,
// and the host's writes, in one transaction when they fit and one by one
// otherwise. A record that cannot be stored leaves its bucket. Each
// leaves inFlight, under commitMu with the commit, and a host's write
// then hears its outcome. A host's puts are called under commitMu.
func (r *Recorder) writeRecords(batch []queuedRecord) {
	failed := make([]bool, len(batch))
	values := make([][]byte, len(batch))
	for i, q := range batch {
		if q.write != nil {
			continue
		}
		v, err := json.Marshal(q.rec)
		if err != nil {
			r.logErr(err, "usage: store record")
			failed[i] = true
		}
		values[i] = v
	}
	if r.beforeWrite != nil {
		r.beforeWrite()
	}
	errs := make([]error, len(batch))
	r.commitMu.Lock()
	// The host's puts are read under commitMu, so that the commits carry
	// their values in the order they were read: after Close, writes run on
	// their callers' goroutines, and a value read before another commit
	// would otherwise be committed after it.
	puts := make([][]Put, len(batch))
	for i, q := range batch {
		if q.write != nil && q.write.puts != nil {
			puts[i] = q.write.puts()
		}
	}
	all := make([]int, 0, len(batch))
	for i := range batch {
		if !failed[i] {
			all = append(all, i)
		}
	}
	if err := r.commit(batch, all, values, puts); err != nil {
		for _, i := range all {
			if err := r.commit(batch, []int{i}, values, puts); err != nil {
				errs[i] = err
				if batch[i].write == nil {
					r.logErr(err, "usage: store record")
					failed[i] = true
				}
			}
		}
	}
	r.mu.Lock()
	for i, q := range batch {
		if failed[i] {
			addToBucket(r.buckets, q.rec.At, func(t *Totals) { t.remove(q.rec) })
		}
		delete(r.inFlight, q.seq)
	}
	r.written.Broadcast()
	r.mu.Unlock()
	r.commitMu.Unlock()
	for i, q := range batch {
		if q.write != nil && q.write.done != nil {
			q.write.done(errs[i])
		}
	}
}

// commit writes the items of batch at the indexes in one transaction: the
// records, with what they add to their hours' totals, and the host's puts,
// and TotalsVersionKey when the store is marked and the transaction holds
// a record. A conflict on an hour's totals (another Recorder on the store)
// is tried again.
func (r *Recorder) commit(batch []queuedRecord, idx []int, values [][]byte, puts [][]Put) error {
	if len(idx) == 0 {
		return nil
	}
	hours := map[int64]*Totals{}
	for _, i := range idx {
		if batch[i].write == nil {
			rec := batch[i].rec
			addToBucket(hours, rec.At, func(t *Totals) { t.Add(rec) })
		}
	}
	var err error
	for range 3 {
		err = r.opts.Store.Update(func(tx *store.Tx) error {
			for _, i := range idx {
				if batch[i].write != nil {
					for _, p := range puts[i] {
						var err error
						if p.Delete {
							err = tx.Delete(p.Key)
						} else {
							err = tx.Put(p.Key, p.Value)
						}
						if err != nil {
							return err
						}
					}
					continue
				}
				if err := tx.PutWithTTL(RecordPrefix+batch[i].rec.ID, values[i], r.opts.Retention); err != nil {
					return err
				}
				if r.answered {
					if err := tx.PutWithTTL(OutboxPrefix+batch[i].rec.ID, values[i], r.opts.Retention); err != nil {
						return err
					}
				}
			}
			if err := addHours(tx, hours, r.opts.Retention); err != nil {
				return err
			}
			if r.marked && len(hours) > 0 {
				return tx.Put(TotalsVersionKey, []byte(totalsVersion))
			}
			return nil
		})
		if !errors.Is(err, badger.ErrConflict) {
			return err
		}
	}
	return err
}

// hourKey is the store key of the totals of hour h.
func hourKey(h int64) string { return HourPrefix + strconv.FormatInt(h, 10) }

// addHours adds the totals of hours to their stored totals in tx. A key
// expires retention after its hour ends, with the last record it counts.
func addHours(tx *store.Tx, hours map[int64]*Totals, retention time.Duration) error {
	for h, t := range hours {
		key := hourKey(h)
		var stored Totals
		switch err := tx.GetJSON(key, &stored); {
		case errors.Is(err, badger.ErrKeyNotFound):
		case err != nil:
			return err
		}
		stored.merge(*t)
		v, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		// Badger sets the expiry from its own clock read a moment later,
		// in whole seconds: the hour's end plus retention, to the second.
		expires := time.Unix((h+1)*3600+int64(retention/time.Second), 0)
		if err := tx.PutWithTTL(key, v, time.Until(expires)); err != nil {
			return err
		}
	}
	return nil
}

// waitWrittenLocked waits, with mu held, until every record up to seq is
// stored or has failed.
func (r *Recorder) waitWrittenLocked(seq uint64) {
	for {
		pending := false
		for s := range r.inFlight {
			if s <= seq {
				pending = true
				break
			}
		}
		if !pending {
			return
		}
		r.written.Wait()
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
		} else if r.answered {
			// One answered before its record was stored stays: it is sent
			// once more, and the collector knows it by its id.
			if err := r.opts.Store.DeleteOneByKey(OutboxPrefix + rec.ID); err != nil {
				r.logErr(err, "usage: delete outbox record")
			}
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

// Start loads the totals from the hour totals the store keeps (a store
// written before v0.41.0 has its records counted into them once, with one
// scan), sends a heartbeat, gives a Local without a Publisher what waits in
// the outbox, and then every HeartbeatInterval retries the outbox and sends a
// heartbeat. RecordRun waits on neither read. A second
// call does nothing.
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
	r.giveOutbox()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
			r.giveOutbox()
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
	r.writeMu.Lock()
	r.writesClosed = true
	close(r.writes)
	r.writeMu.Unlock()
	<-r.writesDone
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
	Notional  bool      `json:"notional"`
}

// load sets the buckets from the hour totals the store keeps, after
// countRecords has made them whole. Under commitMu and mu it opens a read
// of the store and takes the buckets of the records still in flight: the
// read holds every other record of the instance in its hour's totals, and
// none of these. Off the locks it reads the hour totals and adds them to
// what RecordRun added meanwhile. On an error it keeps the records counted
// so far.
func (r *Recorder) load() {
	if err := r.countRecords(); err != nil {
		r.logErr(err, "usage: count the stored records")
	}
	r.commitMu.Lock()
	r.mu.Lock()
	txn := r.opts.Store.DB.NewTransaction(false)
	inFlight := map[int64]*Totals{}
	for _, rec := range r.inFlight {
		if rec != nil {
			addToBucket(inFlight, rec.At, func(t *Totals) { t.Add(*rec) })
		}
	}
	// committed are this process's records already stored, which the read
	// holds: kept should it fail.
	committed := r.buckets
	for h, t := range inFlight {
		if b := committed[h]; b != nil {
			b.unmerge(*t)
		}
	}
	r.buckets = inFlight
	now := r.now()
	r.mu.Unlock()
	r.commitMu.Unlock()

	hours, err := readWindow(txn, now, r.opts.Retention)
	txn.Discard()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.logErr(err, "usage: load the hour totals")
		hours = committed
	}
	for h, t := range hours {
		if b := r.buckets[h]; b != nil {
			b.merge(*t)
		} else {
			r.buckets[h] = t
		}
	}
}

// windowGets is the most hours readWindow reads one by one.
const windowGets = 2000

// readWindow reads the hour totals in txn that Totals can count at now:
// the hours of the retention window, and the next one. It gets each by its
// key, which never reads a key's older versions (the writer writes an
// hour's key at each commit, and the versions stay until a compaction),
// so it takes the same time whatever the number of commits. A window of
// more than windowGets hours is read with readHours.
func readWindow(txn *badger.Txn, now time.Time, retention time.Duration) (map[int64]*Totals, error) {
	last := now.Unix() / 3600
	first := now.Add(-retention).Unix()/3600 - 1
	if last-first > windowGets || first > last {
		return readHours(txn)
	}
	hours := map[int64]*Totals{}
	for h := first; h <= last+1; h++ {
		item, err := txn.Get([]byte(hourKey(h)))
		if errors.Is(err, badger.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var t Totals
		if err := item.Value(func(v []byte) error { return json.Unmarshal(v, &t) }); err != nil {
			return nil, err
		}
		hours[h] = &t
	}
	return hours, nil
}

// readHours reads every hour's totals in txn, walking the prefix.
func readHours(txn *badger.Txn) (map[int64]*Totals, error) {
	hours := map[int64]*Totals{}
	opts := badger.DefaultIteratorOptions
	opts.Prefix = []byte(HourPrefix)
	it := txn.NewIterator(opts)
	defer it.Close()
	for it.Rewind(); it.Valid(); it.Next() {
		item := it.Item()
		h, err := strconv.ParseInt(string(item.Key()[len(HourPrefix):]), 10, 64)
		if err != nil {
			continue
		}
		var t Totals
		if err := item.Value(func(v []byte) error { return json.Unmarshal(v, &t) }); err != nil {
			return nil, err
		}
		hours[h] = &t
	}
	return hours, nil
}

// countRecords counts the records of a store without TotalsVersionKey (one
// written before v0.41.0) into its hour totals: it scans the records in a
// read of the store, adds to each hour what its records hold beyond its
// stored totals (those of the records this version wrote, which are
// counted already), and writes that and the key in one transaction under
// commitMu. The writer goes on meanwhile; RecordRun never waits on the
// scan. With the key it does nothing: countLater made the totals whole
// when the Recorder was made.
func (r *Recorder) countRecords() error {
	r.commitMu.Lock()
	marked := r.marked
	r.commitMu.Unlock()
	if marked {
		return nil
	}
	txn := r.opts.Store.DB.NewTransaction(false)
	defer txn.Discard()
	records, diff := scanRecords(txn, 0)
	stored, err := readHours(txn)
	if err != nil {
		return err
	}
	for h, t := range stored {
		addToBucket(diff, time.Unix(h*3600, 0), func(d *Totals) { d.unmerge(*t) })
	}

	r.commitMu.Lock()
	defer r.commitMu.Unlock()
	if err := r.addCounted(diff); err != nil {
		return err
	}
	r.marked = true
	r.logCounted("usage: the stored records counted into the hour totals, once", records, len(diff))
	return nil
}

// countLater counts the records in txn of a version after since, the version
// of TotalsVersionKey in txn, into the hour totals. Each commit of records writes
// the key again while the store is marked, so those were stored by a
// version before v0.41.0 since the last commit or count (a downgrade and
// back), and none is in an hour's totals. NewRecorder calls it before the
// writer runs: the writer's first commit moves the key past them.
func (r *Recorder) countLater(txn *badger.Txn, since uint64) error {
	records, diff := scanRecords(txn, since)
	if records == 0 {
		return nil
	}
	if err := r.addCounted(diff); err != nil {
		return err
	}
	r.logCounted("usage: records stored by an earlier version counted into the hour totals", records, len(diff))
	return nil
}

// scanRecords totals the records in txn of a version after since (0: every
// record) per hour, and answers how many it read.
func scanRecords(txn *badger.Txn, since uint64) (int, map[int64]*Totals) {
	records, hours := 0, map[int64]*Totals{}
	opts := badger.DefaultIteratorOptions
	opts.Prefix = []byte(RecordPrefix)
	// Each value is read once, in place: no copies made ahead.
	opts.PrefetchValues = false
	// The records committed with the key share its version: only those of
	// later versions are read.
	opts.SinceTs = since
	it := txn.NewIterator(opts)
	defer it.Close()
	for it.Rewind(); it.Valid(); it.Next() {
		var c recordCounts
		if err := it.Item().Value(func(v []byte) error { return json.Unmarshal(v, &c) }); err != nil {
			continue // a record that does not decode counts for nothing
		}
		records++
		rec := Record{At: c.At, RunRecord: ai.RunRecord{Turns: c.Turns, ToolCalls: c.ToolCalls, Error: c.Error, Usage: c.Usage, Notional: c.Notional}}
		addToBucket(hours, c.At, func(t *Totals) { t.Add(rec) })
	}
	return records, hours
}

// addCounted adds what a count found to the stored hour totals and writes
// TotalsVersionKey, in one transaction. It drops the hours of diff that add
// nothing.
func (r *Recorder) addCounted(diff map[int64]*Totals) error {
	for h, t := range diff {
		if *t == (Totals{}) {
			delete(diff, h)
		}
	}
	var err error
	for range 3 {
		err = r.opts.Store.Update(func(tx *store.Tx) error {
			if err := addHours(tx, diff, r.opts.Retention); err != nil {
				return err
			}
			return tx.Put(TotalsVersionKey, []byte(totalsVersion))
		})
		if !errors.Is(err, badger.ErrConflict) {
			break
		}
	}
	return err
}

func (r *Recorder) logCounted(msg string, records, hours int) {
	if r.opts.Logger != nil {
		r.opts.Logger.InfoE().Str("instance", r.opts.Instance).Int("records", records).Int("hours", hours).Msg(msg)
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

// giveOutbox gives Local what waits in the outbox, oldest first, where Local
// is the only one to take a record: the store was that of an instance with a
// Publisher. Each leaves the outbox once Local has stored it. It stops at the
// first failure, for the next heartbeat, and when the Recorder closes.
func (r *Recorder) giveOutbox() {
	if r.opts.Local == nil || r.opts.Publisher != nil {
		return
	}
	given := 0
	defer func() {
		if given > 0 && r.opts.Logger != nil {
			r.opts.Logger.InfoE().Str("instance", r.opts.Instance).Int("records", given).Msg("usage: the records that waited in the outbox are stored")
		}
	}()
	for {
		var recs []Record
		if err := r.opts.Store.GetWithQuery(&store.Query{Prefix: OutboxPrefix, Limit: OutboxFlushLimit}, &recs); err != nil {
			r.logErr(err, "usage: read outbox")
			return
		}
		if len(recs) == 0 {
			return
		}
		for _, rec := range recs {
			select {
			case <-r.stop:
				return
			default:
			}
			if err := r.opts.Local.PutRecord(rec); err != nil {
				r.logErr(err, "usage: give an outbox record to the collector")
				return
			}
			if err := r.opts.Store.DeleteOneByKey(OutboxPrefix + rec.ID); err != nil {
				r.logErr(err, "usage: delete outbox record")
				return
			}
			given++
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
	r.mu.Lock()
	r.waitWrittenLocked(r.seq)
	r.mu.Unlock()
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
