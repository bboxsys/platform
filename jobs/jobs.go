// Package jobs runs work that a product asks for and a worker connected
// over NATS does, and keeps a record of each job from its request to its
// outcome. A kind may make its jobs wait for a person's decision first:
// that is how a product builds approvals.
//
// It is the JetStream form of the first job bus (packages job, worker and
// queue, core NATS), which it replaces:
//
//	stream JOBS          a work queue (package workqueue) on jobs.run.{kind};
//	                     one message per job to run, message id the job id
//	KV bucket JOBS       the record of every job, key j.{id}; its latest
//	                     revision alone
//	jobs.cancel.{id}     core NATS: a cancel reaches the worker running it
//	jobs.changed         core NATS, empty: a record changed (a hint for
//	                     watchers; the bucket is the truth)
//
// Every change of a record is a compare-and-set on its revision, so two
// deciders, or a decider and a canceller, never both win. A record never
// holds an error's text, and no log line holds a payload, a result, a
// summary or an error's text: lines name the job id, the kind, the state,
// the attempt and the duration.
//
//	svc, err := jobs.New(ctx, nc, jobs.Config{Logger: l})
//	svc.Register(jobs.Kind{Name: "media.thumbnail", Timeout: time.Minute, Describe: describe})
//	w, err := svc.Work(ctx, "media.thumbnail", jobs.WorkerConfig{Concurrency: 2}, handle)
//	rec, err := svc.Submit(ctx, jobs.Request{Kind: "media.thumbnail", Payload: p, Requester: who})
package jobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/workqueue"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/oklog/ulid/v2"
)

// Names and limits.
const (
	StreamName = "JOBS"
	BucketName = "JOBS"
	// RunPrefix + kind is where a job to run is published.
	RunPrefix = "jobs.run."
	// CancelPrefix + id reaches the worker running a job.
	CancelPrefix = "jobs.cancel."
	// ChangedSubject carries an empty message whenever a record changes.
	ChangedSubject = "jobs.changed"
	// MaxPayload is the largest payload or result, in bytes.
	MaxPayload = 64 << 10
	// History is how many revisions of a record the bucket keeps: the
	// latest alone, so a redacted payload is gone from the bucket and not
	// only from its last revision.
	History = 1
	// DefaultMaxAge is how long a record is kept after its last change.
	DefaultMaxAge = 30 * 24 * time.Hour
	// DefaultWait is how long an approval waits for a decision.
	DefaultWait = 24 * time.Hour
	// DefaultTimeout bounds one attempt of a run.
	DefaultTimeout = 10 * time.Minute
	// DefaultDeadline is how long a queued job may wait to finish, from
	// the moment it is queued.
	DefaultDeadline = time.Hour
	// DefaultAttempts is how many times a run is tried.
	DefaultAttempts = 3
	// OutcomeInterrupted is the Record.Outcome of a failed job of an
	// AtMostOnce kind whose run was started and whose end nobody heard:
	// whether it took effect is not known. The sweep of a process that did
	// not register a job's kind uses it too.
	OutcomeInterrupted = "interrupted"
)

// State is where a job is in its life.
type State string

const (
	StateAwaitingApproval State = "awaiting_approval"
	StateQueued           State = "queued"
	StateRunning          State = "running"
	StateSucceeded        State = "succeeded"
	StateFailed           State = "failed"
	StateCancelled        State = "cancelled"
	StateExpired          State = "expired"
	StateRejected         State = "rejected"
)

// Final reports whether no further change can happen to a job in s.
func (s State) Final() bool {
	switch s {
	case StateSucceeded, StateFailed, StateCancelled, StateExpired, StateRejected:
		return true
	}
	return false
}

var (
	ErrNotFound       = errors.New("jobs: no such job")
	ErrConflict       = errors.New("jobs: the job is not in a state that allows this")
	ErrUnknownKind    = errors.New("jobs: no such kind")
	ErrInvalidPayload = errors.New("jobs: invalid payload")
	ErrTooLarge       = errors.New("jobs: payload or result larger than 64 KiB")
	ErrExpired        = errors.New("jobs: the decision came after the job expired")
	errCancelled      = errors.New("jobs: cancelled")
)

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*$`)

// Kind describes one kind of job. Name and Describe are required.
type Kind struct {
	// Name is dotted lower case, at most 64 characters: "knowledge.reindex".
	Name string
	// Approval makes every job of the kind wait for a decision.
	Approval bool
	// Wait is how long a decision may take; zero means DefaultWait.
	Wait time.Duration
	// Timeout bounds one attempt; zero means DefaultTimeout.
	Timeout time.Duration
	// Deadline bounds a queued job until it finishes; zero means
	// DefaultDeadline.
	Deadline time.Duration
	// Attempts is how many times a run is tried; zero means
	// DefaultAttempts.
	Attempts int
	// AtMostOnce: a run that was started is never started again. Attempts is
	// 1; a delivery that finds the record running ends it failed, with the
	// outcome OutcomeInterrupted: whether the run took effect is not known.
	// So does the sweep past the deadline. A handler's error ends the job
	// failed, as any kind's last attempt does, and one that ends without an
	// error succeeded, a cancel that came too late or not. A job still
	// queued was not started, and runs. For work that must not happen
	// twice, such as a message sent to a person. It holds as far as the record does: a NATS
	// server syncs its streams to disk every two minutes unless told
	// otherwise (sync_interval), and one whose machine loses power may
	// forget that a run was started.
	AtMostOnce bool
	// Describe checks a payload and says what the job will do, in words
	// a person approves: the record's summary. An error refuses the
	// payload; its text goes back to the submitter.
	Describe func(payload json.RawMessage) (string, error)
	// Inline jobs are run by the process that submitted them, not by a
	// worker: nothing is published, and that process calls Start and
	// Finish once the job is queued.
	Inline bool
	// Redact clears the payload when the job ends (whatever its outcome)
	// and replaces the summary with RedactedSummary when it is set: for
	// a payload that holds a person's text, kept only while it waits.
	Redact          bool
	RedactedSummary string
}

// Request is a job asked for.
type Request struct {
	Kind    string
	Payload json.RawMessage
	// Requester is who asks: a user's id or a public key.
	Requester string
	// Origin is where the request came from: console, telegram, agent,
	// api, schedule.
	Origin string
	// Key makes a request idempotent: the same requester, kind and key
	// answer the job made the first time.
	Key string
}

// Decision is a person's answer to a job awaiting approval.
type Decision struct {
	Approved bool      `json:"approved"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Via      string    `json:"via,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// Cancel records who cancelled a job and when.
type Cancel struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// Progress is a running job's last report.
type Progress struct {
	Percent int    `json:"percent"`
	Note    string `json:"note,omitempty"`
}

// Record is a job as the bucket holds it.
type Record struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	State     State           `json:"state"`
	Requester string          `json:"requester"`
	Origin    string          `json:"origin,omitempty"`
	Summary   string          `json:"summary"`
	Payload   json.RawMessage `json:"payload"`
	Key       string          `json:"key,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	ExpiresAt *time.Time      `json:"expires_at,omitempty"`
	Deadline  *time.Time      `json:"deadline,omitempty"`
	StartedAt *time.Time      `json:"started_at,omitempty"`
	EndedAt   *time.Time      `json:"ended_at,omitempty"`
	Attempts  int             `json:"attempts"`
	Progress  *Progress       `json:"progress,omitempty"`
	Decision  *Decision       `json:"decision,omitempty"`
	Cancel    *Cancel         `json:"cancel,omitempty"`
	// Outcome is the final state's word, or OutcomeInterrupted; Code an
	// HTTP-like status a handler gave its failure.
	Outcome string          `json:"outcome,omitempty"`
	Code    int             `json:"code,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	// Revision is the bucket's revision of this record; not stored.
	Revision uint64 `json:"-"`
}

// Config configures a Service.
type Config struct {
	// Domain is the JetStream domain; empty for the local one.
	Domain string
	// MaxAge is how long a record is kept after its last change; zero
	// means DefaultMaxAge.
	MaxAge time.Duration
	// SweepEvery is how often waiting jobs are checked for expiry; zero
	// means 30 s.
	SweepEvery time.Duration
	// ReconcileEvery is how often queued jobs are published again; zero
	// means 5 min.
	ReconcileEvery time.Duration
	Logger         *logger.Logger
	// Now is the clock; nil means time.Now. For tests.
	Now func() time.Time
}

// Service submits, decides, cancels and lists jobs, and runs workers.
type Service struct {
	nc     *nats.Conn
	kv     jetstream.KeyValue
	queue  *workqueue.Queue
	log    *logger.Logger
	now    func() time.Time
	cfg    Config
	mu     sync.RWMutex
	kinds  map[string]Kind
	cancel context.CancelFunc
	done   chan struct{}
	recon  *workqueue.Reconciler
}

// New opens (or creates) the stream and the bucket on nc's account and
// starts the sweeper and the reconciler. Close stops them.
func New(ctx context.Context, nc *nats.Conn, cfg Config) (*Service, error) {
	if nc == nil {
		return nil, errors.New("jobs: no NATS connection")
	}
	if cfg.Logger == nil {
		cfg.Logger = logger.NewLogger("platform", "jobs")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	if cfg.SweepEvery <= 0 {
		cfg.SweepEvery = 30 * time.Second
	}
	if cfg.ReconcileEvery <= 0 {
		cfg.ReconcileEvery = 5 * time.Minute
	}
	q, err := workqueue.New(ctx, nc, workqueue.Config{
		Stream: StreamName, Subjects: []string{RunPrefix + ">"}, Domain: cfg.Domain, Logger: cfg.Logger,
		MaxBytes: 256 << 20,
	})
	if err != nil {
		return nil, err
	}
	var js jetstream.JetStream
	if cfg.Domain != "" {
		js, err = jetstream.NewWithDomain(nc, cfg.Domain)
	} else {
		js, err = jetstream.New(nc)
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: jetstream: %w", err)
	}
	kv, err := js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket: BucketName, History: History, TTL: cfg.MaxAge, Storage: jetstream.FileStorage,
		MaxValueSize: 4 * MaxPayload, Description: "job records",
	})
	if err != nil {
		return nil, fmt.Errorf("jobs: bucket: %w", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s := &Service{
		nc: nc, kv: kv, queue: q, log: cfg.Logger, now: cfg.Now, cfg: cfg,
		kinds: map[string]Kind{}, cancel: cancel, done: make(chan struct{}),
	}
	s.recon = q.StartReconciler(runCtx, s.outstanding, cfg.ReconcileEvery)
	go s.sweepLoop(runCtx)
	return s, nil
}

// Close stops the sweeper and the reconciler. Workers stop on their own.
func (s *Service) Close() {
	s.cancel()
	s.recon.Stop()
	<-s.done
}

// Register adds a kind; a kind registered again replaces the first.
func (s *Service) Register(k Kind) error {
	if len(k.Name) > 64 || !kindPattern.MatchString(k.Name) {
		return fmt.Errorf("jobs: kind name %q is not dotted lower case of at most 64 characters", k.Name)
	}
	if k.Describe == nil {
		return fmt.Errorf("jobs: kind %s has no Describe", k.Name)
	}
	if k.AtMostOnce {
		k.Attempts = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds[k.Name] = k
	return nil
}

// Kind answers a registered kind.
func (s *Service) Kind(name string) (Kind, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	k, ok := s.kinds[name]
	return k, ok
}

// Kinds answers every registered kind, by name.
func (s *Service) Kinds() []Kind {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Kind, 0, len(s.kinds))
	for _, k := range s.kinds {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func or[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

func recordKey(id string) string { return "j." + id }

func idemKey(requester, kind, key string) string {
	h := sha256.Sum256([]byte(requester + "\x00" + kind + "\x00" + key))
	return "k." + hex.EncodeToString(h[:16])
}

// object checks that raw is a JSON object of at most MaxPayload bytes; an
// empty one is {}.
func object(raw json.RawMessage) (json.RawMessage, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if len(raw) > MaxPayload {
		return nil, ErrTooLarge
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, fmt.Errorf("%w: not a JSON object", ErrInvalidPayload)
	}
	return raw, nil
}

// Submit makes a job. A kind with Approval waits for Decide; any other is
// queued at once. A request with a Key the requester used before for the
// kind answers the record made then.
func (s *Service) Submit(ctx context.Context, r Request) (*Record, error) {
	k, ok := s.Kind(r.Kind)
	if !ok {
		return nil, ErrUnknownKind
	}
	payload, err := object(r.Payload)
	if err != nil {
		return nil, err
	}
	summary, err := k.Describe(payload)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidPayload, err)
	}
	now := s.now().UTC()
	id := ulid.MustNew(ulid.Timestamp(now), rand.Reader).String()
	if r.Key != "" {
		ik := idemKey(r.Requester, r.Kind, r.Key)
		if _, err := s.kv.Create(ctx, ik, []byte(id)); err != nil {
			if !errors.Is(err, jetstream.ErrKeyExists) {
				return nil, fmt.Errorf("jobs: key: %w", err)
			}
			e, gerr := s.kv.Get(ctx, ik)
			if gerr != nil {
				return nil, fmt.Errorf("jobs: key: %w", gerr)
			}
			return s.Get(ctx, string(e.Value()))
		}
	}
	rec := &Record{
		ID: id, Kind: r.Kind, Requester: r.Requester, Origin: r.Origin, Summary: summary,
		Payload: payload, Key: r.Key, CreatedAt: now, UpdatedAt: now,
	}
	if k.Approval {
		rec.State = StateAwaitingApproval
		exp := now.Add(or(k.Wait, DefaultWait))
		rec.ExpiresAt = &exp
	} else {
		rec.State = StateQueued
		dl := now.Add(or(k.Deadline, DefaultDeadline))
		rec.Deadline = &dl
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	rev, err := s.kv.Create(ctx, recordKey(id), b)
	if err != nil {
		return nil, fmt.Errorf("jobs: record: %w", err)
	}
	rec.Revision = rev
	s.logState(rec, "submitted")
	if rec.State == StateQueued {
		if err := s.publish(ctx, rec); err != nil {
			// The reconciler publishes it again.
			s.log.WarnE().Str("id", id).Str("kind", r.Kind).Msg("jobs: publish failed; the reconciler will retry")
		}
	}
	s.changed()
	return rec, nil
}

func (s *Service) publish(ctx context.Context, rec *Record) error {
	if k, ok := s.Kind(rec.Kind); ok && k.Inline {
		return nil // its own process runs it
	}
	_, err := s.queue.Publish(ctx, workqueue.Item{Subject: RunPrefix + rec.Kind, MsgID: rec.ID, Data: []byte(rec.ID)})
	return err
}

func (s *Service) changed() {
	_ = s.nc.Publish(ChangedSubject, nil)
}

// Get answers one record.
func (s *Service) Get(ctx context.Context, id string) (*Record, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	e, err := s.kv.Get(ctx, recordKey(id))
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: get: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(e.Value(), &rec); err != nil {
		return nil, fmt.Errorf("jobs: record %s does not decode: %w", id, err)
	}
	rec.Revision = e.Revision()
	return &rec, nil
}

func validID(id string) bool {
	_, err := ulid.ParseStrict(id)
	return err == nil
}

// update reads a record, lets change edit it, and writes it if the record
// did not move meanwhile; a record that moved is read again and changed
// again. change answering an error stops with it.
func (s *Service) update(ctx context.Context, id string, change func(r *Record) error) (*Record, error) {
	for range 8 {
		rec, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := change(rec); err != nil {
			return rec, err
		}
		rec.UpdatedAt = s.now().UTC()
		b, err := json.Marshal(rec)
		if err != nil {
			return nil, err
		}
		rev, err := s.kv.Update(ctx, recordKey(id), b, rec.Revision)
		if errors.Is(err, jetstream.ErrKeyExists) || isRevisionMismatch(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("jobs: update: %w", err)
		}
		rec.Revision = rev
		s.changed()
		return rec, nil
	}
	return nil, ErrConflict
}

func isRevisionMismatch(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return true
	}
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

func (s *Service) finish(r *Record, st State) {
	now := s.now().UTC()
	r.State = st
	r.Outcome = string(st)
	r.EndedAt = &now
	if k, ok := s.Kind(r.Kind); ok && k.Redact {
		r.Payload = json.RawMessage(`{}`)
		if k.RedactedSummary != "" {
			r.Summary = k.RedactedSummary
		}
	}
}

// interrupt ends a running job of an AtMostOnce kind whose run was started
// and never heard of again.
func (s *Service) interrupt(r *Record) {
	s.finish(r, StateFailed)
	r.Outcome = OutcomeInterrupted
	r.Code = 0
}

// Decide approves or rejects a job awaiting approval. ErrConflict: the
// job is not awaiting approval (decided, cancelled, expired). ErrExpired:
// it waited past its expiry, and is now expired.
func (s *Service) Decide(ctx context.Context, id string, d Decision) (*Record, error) {
	if d.At.IsZero() {
		d.At = s.now().UTC()
	}
	expired := false
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State != StateAwaitingApproval {
			return ErrConflict
		}
		dd := d
		r.Decision = &dd
		if r.ExpiresAt != nil && !s.now().Before(*r.ExpiresAt) {
			expired = true
			r.Decision = nil
			s.finish(r, StateExpired)
			return nil
		}
		if !d.Approved {
			s.finish(r, StateRejected)
			return nil
		}
		k, _ := s.Kind(r.Kind)
		r.State = StateQueued
		dl := s.now().UTC().Add(or(k.Deadline, DefaultDeadline))
		r.Deadline = &dl
		return nil
	})
	if err != nil {
		return rec, err
	}
	if expired {
		s.logState(rec, "expired")
		return rec, ErrExpired
	}
	s.logState(rec, "decided")
	if rec.State == StateQueued {
		if err := s.publish(ctx, rec); err != nil {
			s.log.WarnE().Str("id", id).Str("kind", rec.Kind).Msg("jobs: publish failed; the reconciler will retry")
		}
	}
	return rec, nil
}

// Cancel ends a job that has not finished: at once when it waits, through
// its worker when it runs (the record then shows the cancel until the
// worker stops). ErrConflict: the job already finished.
func (s *Service) Cancel(ctx context.Context, id, by string) (*Record, error) {
	running := false
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State.Final() {
			return ErrConflict
		}
		r.Cancel = &Cancel{By: by, At: s.now().UTC()}
		running = r.State == StateRunning
		if !running {
			s.finish(r, StateCancelled)
		}
		return nil
	})
	if err != nil {
		return rec, err
	}
	if running {
		_ = s.nc.Publish(CancelPrefix+id, nil)
	}
	s.logState(rec, "cancel")
	return rec, nil
}

// Filter narrows List. Empty fields do not filter.
type Filter struct {
	States    []State
	Kinds     []string
	Requester string
	// Before is a job id: only older jobs.
	Before string
	// Limit is at most 500; zero means 100.
	Limit int
}

// Page is one page of List, newest first; Next is the Before of the next
// page, empty on the last.
type Page struct {
	Jobs []*Record `json:"jobs"`
	Next string    `json:"next,omitempty"`
}

// List answers jobs newest first.
func (s *Service) List(ctx context.Context, f Filter) (*Page, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)
	ids, err := s.ids(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(ids)
	slices.Reverse(ids)
	page := &Page{Jobs: []*Record{}}
	for _, id := range ids {
		if f.Before != "" && id >= f.Before {
			continue
		}
		rec, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(f.States) > 0 && !slices.Contains(f.States, rec.State) {
			continue
		}
		if len(f.Kinds) > 0 && !slices.Contains(f.Kinds, rec.Kind) {
			continue
		}
		if f.Requester != "" && rec.Requester != f.Requester {
			continue
		}
		if len(page.Jobs) == limit {
			page.Next = page.Jobs[limit-1].ID
			break
		}
		page.Jobs = append(page.Jobs, rec)
	}
	return page, nil
}

// ids answers the id of every record the bucket holds.
func (s *Service) ids(ctx context.Context) ([]string, error) {
	lister, err := s.kv.ListKeysFiltered(ctx, "j.*")
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: keys: %w", err)
	}
	var out []string
	for k := range lister.Keys() {
		out = append(out, strings.TrimPrefix(k, "j."))
	}
	return out, nil
}

func (s *Service) logState(r *Record, what string) {
	if r == nil {
		return
	}
	s.log.InfoE().Str("id", r.ID).Str("kind", r.Kind).Str("state", string(r.State)).
		Int("attempt", r.Attempts).Msg("jobs: " + what)
}

// Start marks an Inline job running: its process is about to run it.
// ErrConflict: the job is not queued.
func (s *Service) Start(ctx context.Context, id string) (*Record, error) {
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State != StateQueued {
			return ErrConflict
		}
		now := s.now().UTC()
		r.State = StateRunning
		r.Attempts++
		r.StartedAt = &now
		return nil
	})
	if err == nil {
		s.logState(rec, "running")
	}
	return rec, err
}

// Finish records the end of an Inline job's run: succeeded with result
// when runErr is nil, failed otherwise (with the code of Fail). The
// error's text is never stored. ErrConflict: the job is not running.
func (s *Service) Finish(ctx context.Context, id string, result json.RawMessage, runErr error) (*Record, error) {
	code := 0
	if runErr != nil {
		var f *failure
		if errors.As(runErr, &f) {
			code = f.code
		}
	} else if len(result) > 0 {
		obj, err := object(result)
		if err != nil {
			return nil, err
		}
		result = obj
	}
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State != StateRunning {
			return ErrConflict
		}
		if runErr != nil {
			s.finish(r, StateFailed)
			r.Code = code
			return nil
		}
		s.finish(r, StateSucceeded)
		r.Result = result
		return nil
	})
	if err == nil {
		s.logState(rec, "finished")
	}
	return rec, err
}

// Expire ends a job that has not finished as expired: an Inline job whose
// process is gone, for one. ErrConflict: it already finished.
func (s *Service) Expire(ctx context.Context, id string) (*Record, error) {
	rec, err := s.update(ctx, id, func(r *Record) error {
		if r.State.Final() {
			return ErrConflict
		}
		s.finish(r, StateExpired)
		return nil
	})
	if err == nil {
		s.logState(rec, "expired")
	}
	return rec, err
}

// Wait answers the job's record once done holds for it: at once, then at
// every change of a record, and at the latest every two seconds. It ends
// with ctx's error.
func (s *Service) Wait(ctx context.Context, id string, done func(*Record) bool) (*Record, error) {
	changed := make(chan struct{}, 1)
	sub, err := s.nc.Subscribe(ChangedSubject, func(*nats.Msg) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err == nil {
		defer func() { _ = sub.Unsubscribe() }()
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		rec, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if done(rec) {
			return rec, nil
		}
		select {
		case <-ctx.Done():
			return rec, ctx.Err()
		case <-changed:
		case <-tick.C:
		}
	}
}
