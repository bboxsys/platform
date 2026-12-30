package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

const (
	aiUsageRecordPrefix   = "aur:"
	aiUsageInstancePrefix = "aui:"

	// DefaultAIUsageRetention is how long the admin keeps collected records.
	DefaultAIUsageRetention = 90 * 24 * time.Hour
	// AIInstancePruneAfter is how long an instance may stay silent before
	// its row is removed.
	AIInstancePruneAfter = 30 * 24 * time.Hour

	aiUsageDefaultRunsLimit = 100
	aiUsageMaxRunsLimit     = 500

	// aiUsageMaxSessions caps the answer of AIUsageStore.Sessions.
	aiUsageMaxSessions = 200

	// aiUsageBlockCacheSize is the store's block cache (Badger's default
	// is 256 MiB).
	aiUsageBlockCacheSize = 16 << 20
	// aiUsageMemTableSize is the size of one of the store's memory tables
	// (Badger's default is 64 MiB). Badger allocates a table whole, about
	// a third more than its size, at the open and again each time one is
	// full.
	aiUsageMemTableSize = 16 << 20
)

// AI usage summary groupings.
const (
	AIUsageGroupInstance = "instance"
	AIUsageGroupModel    = "model"
	AIUsageGroupAccount  = "account"
	AIUsageGroupDay      = "day"
	// AIUsageGroupIdentity groups by the caller (RunRecord.UserID): a
	// user's public key for an assistant run, the identity for a model
	// gateway call.
	AIUsageGroupIdentity = "identity"
	// AIUsageGroupAlias groups by the model gateway alias; assistant runs
	// have none and fall in the "" group.
	AIUsageGroupAlias = "alias"
	// AIUsageGroupOperation groups by what a gateway call did
	// (RunRecord.Operation); assistant runs have none.
	AIUsageGroupOperation = "operation"
	// AIUsageGroupProvider groups by the provider or the gateway's
	// upstream (RunRecord.Provider).
	AIUsageGroupProvider = "provider"
	// AIUsageGroupSender groups by the public key a record arrived under
	// over NATS; "" for a record that came in process.
	AIUsageGroupSender = "sender"
	// AIUsageGroupOnBehalfAccount and AIUsageGroupOnBehalfUser group by
	// the account and the user a model gateway call was made for, as the
	// key holder named them (RunRecord.OnBehalfAccount, OnBehalfUser): a
	// claim nothing checked. Records that name none, every record stored
	// before the fields existed among them, fall in the "" group.
	AIUsageGroupOnBehalfAccount = "on_behalf_account"
	AIUsageGroupOnBehalfUser    = "on_behalf_user"
)

// AIInstanceSummary is one running AI instance ({instance}@{host}) as the
// collector last saw it.
type AIInstanceSummary struct {
	ID            string `json:"id"`
	Instance      string `json:"instance"`
	Service       string `json:"service,omitempty"`
	Host          string `json:"host"`
	Version       string `json:"version,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	SourceAccount string `json:"source_account,omitempty"`
	// Sender is the public key of the last accepted message's subject;
	// "" for an instance that reports in process (or, before v0.40.0, on a
	// subject without the key).
	Sender          string       `json:"sender,omitempty"`
	StartedAt       time.Time    `json:"started_at"`
	LastSeen        time.Time    `json:"last_seen"`
	Online          bool         `json:"online"`
	IntervalSeconds int          `json:"interval_seconds"`
	Totals          usage.Totals `json:"totals"`
	LastRunAt       time.Time    `json:"last_run_at"`
	// Unsigned is set when the sender is an agent whose messages over NATS
	// come to this process without its signature (UnsignedAgents). Instances
	// sets it; it is not stored.
	Unsigned bool `json:"unsigned,omitempty"`
}

// AIUsageGroup is the totals of the records sharing one grouping key.
type AIUsageGroup struct {
	// Key is the group's values joined with "|" in the order the fields
	// were asked; for one field, the value.
	Key string `json:"key"`
	// Values maps each field asked to the group's value.
	Values map[string]string `json:"values"`
	Totals usage.Totals      `json:"totals"`
	// FirstAt and LastAt are the earliest and the latest time of the
	// group's records.
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

// AIRunQuery filters and pages AIUsageStore.Runs. Empty fields match all.
type AIRunQuery struct {
	Instance  string
	Host      string
	AccountID string
	Model     string
	Limit     int
	Offset    int
}

// aiInstanceRow is the stored form of an instance.
type aiInstanceRow struct {
	AIInstanceSummary
	FirstSeen    time.Time `json:"first_seen"`
	HasHeartbeat bool      `json:"has_heartbeat"`
	// HeartbeatAt is when the instance measured the Totals of its last
	// heartbeat. A record newer than that is added to Totals as it
	// arrives, so the page is current between heartbeats; an older one is
	// already counted in them.
	HeartbeatAt time.Time `json:"heartbeat_at"`
	// RecordTotals is set on a row whose Totals, until its first
	// heartbeat, are those of its records, added as they arrive. A row
	// without a heartbeat written before v0.40.0 lacks it, and is given
	// its records' totals once at the store's open.
	RecordTotals bool `json:"record_totals,omitempty"`
}

// AIUsageStore is the admin's aggregate of the AI usage every instance
// reports, on its own BadgerDB. Records are kept by ID for a retention
// period, so a record published twice is counted once; instances are kept
// by {instance}@{host} from heartbeats and records. It implements
// usage.Local for the admin's own assistant.
type AIUsageStore struct {
	*store.Store
	log       *logger.Logger
	retention time.Duration
	mu        sync.Mutex
	now       func() time.Time
	// epochs are the retentions the store's records were written with
	// (ai_usage_retention.go); set at the open.
	epochs usageEpochs

	// gate holds the collector's rate buckets and uncounted drops.
	gate *collectGate
	// reserved are the instance names that are not anybody's: each with the
	// capability whose holder alone reports under it from another process
	// (ReserveInstanceFor), "" for one that reports in this process, under
	// whose name nothing that arrives is taken (ReserveInstance).
	reservedMu sync.RWMutex
	reserved   map[string]string
	// holders tells who holds a capability; nil without an admin server.
	holders capabilityHolders
	// senders tells whose a public key is; nil without an admin server,
	// and then a subject's key is taken as it is (senderProved). signing
	// are the agents that have signed a message to this process, unsigned
	// those that have not and under whose key one came without a signature,
	// with when the last did. agentsSign is RequireAgentSignatures.
	senders    identityLookup
	signingMu  sync.Mutex
	signing    map[identityKey]struct{}
	unsigned   map[identityKey]time.Time
	agentsSign atomic.Bool

	// index is the run counts and the summary's hourly totals
	// (ai_usage_index.go), under mu; a fill started at the open adds the
	// records already stored.
	index      usageIndex
	cancelFill context.CancelFunc
	fillDone   chan struct{}
	// indexLimit is the most memory, as estimated, the indexes may hold
	// (usageIndexMaxBytes); past it new combinations are counted under
	// usageOverflow.
	indexLimit int64
	// byInstance is set while every record is counted in the persisted
	// indexes and has its aux key (ai_usage_persist.go): RunsPage filtered
	// by an instance then reads that instance's keys.
	byInstance atomic.Bool
	// countSince is the version of the store after which the fill counts
	// the records without an aux key, when byInstance is not set at open
	// (0: every record).
	countSince uint64

	// queue holds the records of in-process Recorders that QueueRecord
	// took and no write has stored yet, under qmu. queueWriting is set
	// while a goroutine stores them; pending counts the records taken and
	// not yet stored, the queue's and those of a write under way. A write
	// takes its batch under mu, so a read that stores the queue under mu
	// first sees every record queued before it.
	qmu          sync.Mutex
	queue        []usage.Record
	queueWriting bool
	queueClosed  bool
	pending      int
	queueDone    sync.WaitGroup
}

var _ usage.QueuedLocal = (*AIUsageStore)(nil)

// maxQueuedRecords bounds the queue of QueueRecord: past it a record is
// stored before QueueRecord returns.
const maxQueuedRecords = 4096

// NewAIUsageStore opens the store at location. A zero retention means
// DefaultAIUsageRetention. It may differ from the last open's: a record
// and what the indexes count of it keep the life they were written with,
// and those stored from now on have the new one. Opening deletes the
// instance rows dated more than a minute after the open, by last seen or
// by heartbeat: the instance's next heartbeat writes its row again. It
// gives a row without a heartbeat that an older version wrote the totals
// of its records, once.
func NewAIUsageStore(location string, retention time.Duration, l *logger.Logger) (*AIUsageStore, error) {
	return newAIUsageStore(location, retention, l, usageIndexMaxBytes)
}

// newAIUsageStore is NewAIUsageStore with the limit of its indexes.
func newAIUsageStore(location string, retention time.Duration, l *logger.Logger, indexLimit int64) (*AIUsageStore, error) {
	return openAIUsageStore(location, retention, l, indexLimit, time.Now)
}

// openAIUsageStore is newAIUsageStore with its clock.
func openAIUsageStore(location string, retention time.Duration, l *logger.Logger, indexLimit int64, now func() time.Time) (*AIUsageStore, error) {
	memTableSize, err := usageMemTableSize(location)
	if err != nil {
		return nil, err
	}
	st, err := store.NewStore(&store.Options{
		Location:    location,
		Application: "blackbox",
		Component:   "ai_usage_store",
		// What a backup holds is synced at each commit.
		SyncWrites: true,
		// The reads walk the records in key order and read few twice: a
		// small block cache keeps a walk of a large store from filling
		// the heap.
		BlockCacheSize: aiUsageBlockCacheSize,
		MemTableSize:   memTableSize,
	})
	if err != nil {
		return nil, err
	}
	if retention <= 0 {
		retention = DefaultAIUsageRetention
	}
	s := &AIUsageStore{
		Store:      st,
		log:        l,
		retention:  retention,
		now:        now,
		gate:       newCollectGate(usageCollectLimits),
		reserved:   map[string]string{},
		index:      newUsageIndex(),
		indexLimit: indexLimit,
	}
	if err := s.loadEpochs(); err != nil {
		_ = st.Close()
		return nil, err
	}
	removed, err := s.removeRowsAhead()
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	counted, err := s.countOldRowsFromRecords()
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	current, since, err := s.indexCurrent()
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	s.byInstance.Store(current)
	s.countSince = since
	if l != nil {
		l.InfoE().Int("removed", removed).Int("counted", counted).Bool("index_current", current).Msg("ai usage store opened")
	}
	// The hours the summary no longer reads from the index are not read
	// from the disk: a longer retention of before leaves many there.
	s.dropExpired(s.now())
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelFill, s.fillDone = cancel, make(chan struct{})
	go func() {
		defer close(s.fillDone)
		s.fillIndex(ctx)
	}()
	return s, nil
}

// usageMemTableSize is the size of the memory tables to open the store at
// location with: aiUsageMemTableSize, but 0, Badger's default, when a
// process that did not close the store left the log of a memory table
// there. Badger reads such a log back into one table of the size it is
// opened with, and ends the process when the log, which a version with
// larger tables may have written, does not fit.
func usageMemTableSize(location string) (int64, error) {
	files, err := os.ReadDir(location)
	if errors.Is(err, fs.ErrNotExist) {
		return aiUsageMemTableSize, nil
	}
	if err != nil {
		return 0, err
	}
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".mem" {
			return 0, nil
		}
	}
	return aiUsageMemTableSize, nil
}

// Close stops the fill of the index, stores the records queued, and
// closes the store. A record queued after Close is stored at once, and
// fails on the closed store.
func (s *AIUsageStore) Close() error {
	if s.cancelFill != nil {
		s.cancelFill()
		<-s.fillDone
	}
	s.qmu.Lock()
	s.queueClosed = true
	s.qmu.Unlock()
	s.queueDone.Wait()
	s.flushQueue()
	return s.Store.Close()
}

// removeRowsAhead deletes the instance rows whose last seen or heartbeat
// time is more than collectAhead after now.
func (s *AIUsageStore) removeRowsAhead() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.instanceRows()
	if err != nil {
		return 0, err
	}
	limit := s.now().Add(collectAhead)
	var keys [][]byte
	for _, row := range rows {
		if row.LastSeen.After(limit) || row.HeartbeatAt.After(limit) {
			keys = append(keys, []byte(aiUsageInstancePrefix+row.ID))
		}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	return len(keys), s.Store.DeleteKeys(keys)
}

// capabilityHolders is what the store asks of the admin's Store.
type capabilityHolders interface {
	HasCapability(accountID, publicKey, capability string) (bool, error)
	capabilityHeld(capability string) bool
}

// ReserveInstance names an instance that reports in process (usage.Local):
// a record or heartbeat under its name that arrives from another process, over
// NATS or over the route, is not taken, whoever sent it. A usage.Recorder with
// this store as its Local calls it.
func (s *AIUsageStore) ReserveInstance(name string) { s.reserve(name, "") }

// ReserveInstanceFor names an instance that reports from another process: a
// record or heartbeat under its name is taken from the holder of capability
// alone (SetServiceProcesses), over NATS and over the route alike, and from
// the holder at once, whoever has its row. While nobody holds the capability
// nothing is taken under the name. A name that reports in process stays that
// process's.
//
// The model gateway's own name (gateway.UsageInstance) needs no call: it is
// held for the holder of gateway.keys as soon as the host has named one.
func (s *AIUsageStore) ReserveInstanceFor(name, capability string) {
	if capability != "" {
		s.reserve(name, capability)
	}
}

func (s *AIUsageStore) reserve(name, capability string) {
	s.reservedMu.Lock()
	defer s.reservedMu.Unlock()
	if holder, ok := s.reserved[name]; ok && holder == "" {
		return
	}
	s.reserved[name] = capability
}

// mayReport reports whether a sender of another process may report as an
// instance (taken), and whether the instance is its own by the host's word
// (owner): it then takes the instance's row at once (anothers).
func (s *AIUsageStore) mayReport(instance, accountID, sender string) (owner, taken bool) {
	s.reservedMu.RLock()
	capability, reserved := s.reserved[instance]
	s.reservedMu.RUnlock()
	if !reserved && instance == gateway.UsageInstance && s.holders != nil && s.holders.capabilityHeld(CapabilityGatewayKeys) {
		// Sessions reads this one instance, and the gateway of the
		// installation is known. Where the host names none, the name is one
		// as any other.
		capability, reserved = CapabilityGatewayKeys, true
	}
	if !reserved {
		return false, true
	}
	if capability == "" || s.holders == nil {
		return false, false
	}
	// Who holds it cannot be told between a start and the host's word: then
	// it is nobody yet, and a sender with an answer sends again.
	holds, err := s.holders.HasCapability(accountID, sender, capability)
	return holds && err == nil, holds && err == nil
}

// online reports whether an instance last seen then is online at now:
// within usage.OfflineAfter of its heartbeat intervals.
func online(sum AIInstanceSummary, now time.Time) bool {
	interval := sum.IntervalSeconds
	if interval <= 0 {
		interval = int(usage.DefaultHeartbeatInterval / time.Second)
	}
	return !sum.LastSeen.IsZero() &&
		now.Sub(sum.LastSeen) <= time.Duration(usage.OfflineAfter*interval)*time.Second
}

// aiInstanceID is the key of one running instance.
func aiInstanceID(instance, host string) string { return instance + "@" + host }

func (s *AIUsageStore) exists(key string) (bool, error) {
	err := s.Store.DB.View(func(txn *badger.Txn) error {
		_, err := txn.Get([]byte(key))
		return err
	})
	if errors.Is(err, badger.ErrKeyNotFound) {
		return false, nil
	}
	return err == nil, err
}

// getInstance loads an instance row; ok is false when there is none.
func (s *AIUsageStore) getInstance(id string) (aiInstanceRow, bool, error) {
	var row aiInstanceRow
	err := s.Store.GetOne(aiUsageInstancePrefix+id, &row)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return aiInstanceRow{}, false, nil
	}
	if err != nil {
		return aiInstanceRow{}, false, err
	}
	return row, true, nil
}

// PutRecord stores a record by ID. A record whose ID is already stored is
// ignored, so retries never count twice. The instance it came from is
// created or updated in the same transaction.
func (s *AIUsageStore) PutRecord(r usage.Record) error {
	_, err := s.addRecord(r, false)
	return err
}

// AddRecord stores a record made elsewhere, as an import does, and says
// whether it was new: false for one whose ID is already stored, which
// changes nothing. Its ID is a ULID whose time is within a minute of At,
// since the reads find a record by its ID and count it by its time; an
// importer makes the same ID of the same source each time (the time, and
// a digest for the rest). It is kept the retention from now, or from its
// time when that is later, so an import may bring one older than the
// retention; one brought again after it has expired is new.
//
// The store takes the record's word for who made the call and what it
// cost, as for a record of the process itself: nothing here grants or
// charges anything, but the summary shows it. The caller vouches for it.
func (s *AIUsageStore) AddRecord(r usage.Record) (added bool, err error) {
	if r.At.IsZero() {
		r.At = s.now()
	}
	id, err := ulid.ParseStrict(r.ID)
	if err != nil || id.String() != r.ID || !idAgrees(id, r.At) {
		return false, errors.New("ai usage: an added record's id must be a ULID of its time")
	}
	return s.addRecord(r, false)
}

// idAgrees reports whether a record's id is of its time: within
// collectAhead.
func idAgrees(id ulid.ULID, at time.Time) bool {
	d := ulid.Time(id.Time()).Sub(at)
	return d <= collectAhead && d >= -collectAhead
}

// addRecord stores one record; owner is a sender whose instance it is by the
// host's word (mayReport).
func (s *AIUsageStore) addRecord(r usage.Record, owner bool) (added bool, err error) {
	if r.ID == "" || r.Instance == "" {
		return false, errors.New("ai usage: record needs id and instance")
	}
	if r.At.IsZero() {
		r.At = s.now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	news, errs := s.addRecords([]usage.Record{r}, owner)
	return news[0], errs[0]
}

// QueueRecord takes a record of an in-process Recorder (usage.QueuedLocal)
// without waiting for its write: a goroutine stores what is queued, in
// order, as PutRecord does, in one transaction for as many as it holds.
// Every read stores what is queued before it reads. Past maxQueuedRecords,
// or once Close has begun, the record is stored before QueueRecord
// returns. A record that cannot be stored is logged by instance and
// outcome.
func (s *AIUsageStore) QueueRecord(r usage.Record) {
	if r.ID == "" || r.Instance == "" {
		s.logQueued(r, errors.New("ai usage: record needs id and instance"))
		return
	}
	if r.At.IsZero() {
		r.At = s.now()
	}
	s.qmu.Lock()
	if s.queueClosed || len(s.queue) >= maxQueuedRecords {
		s.qmu.Unlock()
		if err := s.PutRecord(r); err != nil {
			s.logQueued(r, err)
		}
		return
	}
	s.queue = append(s.queue, r)
	s.pending++
	if !s.queueWriting {
		s.queueWriting = true
		s.queueDone.Add(1)
		go s.writeQueue()
	}
	s.qmu.Unlock()
}

// writeQueue stores the queue's records until it finds it empty.
func (s *AIUsageStore) writeQueue() {
	defer s.queueDone.Done()
	for {
		s.mu.Lock()
		s.qmu.Lock()
		batch := s.queue
		s.queue = nil
		if len(batch) == 0 {
			s.queueWriting = false
		}
		s.qmu.Unlock()
		s.storeQueued(batch)
		s.mu.Unlock()
		if len(batch) == 0 {
			return
		}
	}
}

// flushQueue stores what is queued, and waits for a write under way, so
// that a read after it sees every record queued before it.
func (s *AIUsageStore) flushQueue() {
	s.qmu.Lock()
	idle := s.pending == 0
	s.qmu.Unlock()
	if idle {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.qmu.Lock()
	batch := s.queue
	s.queue = nil
	s.qmu.Unlock()
	s.storeQueued(batch)
}

// storeQueued stores a batch the queue gave; the caller holds s.mu.
func (s *AIUsageStore) storeQueued(batch []usage.Record) {
	if len(batch) == 0 {
		return
	}
	for i, err := range s.storeRecords(batch) {
		if err != nil {
			s.logQueued(batch[i], err)
		}
	}
	s.qmu.Lock()
	s.pending -= len(batch)
	s.qmu.Unlock()
}

func (s *AIUsageStore) logQueued(r usage.Record, err error) {
	if s.log != nil {
		s.log.ErrorE().Err(err).Str("instance", r.Instance).Msg("ai usage store: queued record not stored")
	}
}

// storeRecords is addRecords without what was new.
func (s *AIUsageStore) storeRecords(recs []usage.Record) []error {
	_, errs := s.addRecords(recs, false)
	return errs
}

// addRecords stores recs as PutRecord does, in as few transactions as
// hold them, and answers of each whether it was new and why it was not
// stored; the caller holds s.mu. A transaction that fails fails every
// record in it. owner is addRecord's, of all of them.
func (s *AIUsageStore) addRecords(recs []usage.Record, owner bool) (news []bool, errs []error) {
	news, errs = make([]bool, len(recs)), make([]error, len(recs))
	for start := 0; start < len(recs); {
		var stored []indexedRecord
		var at []int // the place in recs of each of stored
		end := start
		minute := expiryMinute(uint64(max(s.now().Add(s.retention).Unix(), 1)))
		err := s.Store.Update(func(tx *store.Tx) error {
			stored, at, end = stored[:0], at[:0], start
			x := s.newTxIndex(tx)
			for end < len(recs) {
				ix, ok, fits, err := s.putRecordTx(x, &recs[end], minute, owner, len(stored) == 0)
				if !fits {
					break
				}
				if errors.Is(err, errAIRecordSender) {
					errs[end] = err
				} else if err != nil {
					end++
					return err
				} else if ok {
					stored, at = append(stored, ix), append(at, end)
				}
				end++
			}
			return x.flush()
		})
		if err != nil {
			for i := start; i < end; i++ {
				errs[i] = err
			}
			start = end
			continue
		}
		for i, ix := range stored {
			s.indexStored(ix)
			news[at[i]] = true
		}
		start = end
	}
	return news, errs
}

// putRecordTx writes r and its instance's row in x's transaction, and
// counts it in the persisted indexes there (txIndex, its count expiring
// in minute), unless r is already stored (ok false) or its row refuses its
// sender (errAIRecordSender). Unless force, it writes nothing and answers
// fits false when the writes would not fit in the transaction.
func (s *AIUsageStore) putRecordTx(x *txIndex, r *usage.Record, minute int64, owner, force bool) (ix indexedRecord, ok, fits bool, err error) {
	tx := x.tx
	key := aiUsageRecordPrefix + r.ID
	found, err := tx.Has(key)
	if err != nil || found {
		return ix, false, true, err
	}
	id := aiInstanceID(r.Instance, r.Host)
	rowKey := aiUsageInstancePrefix + id
	var row aiInstanceRow
	err = tx.GetJSON(rowKey, &row)
	exists := err == nil
	if errors.Is(err, badger.ErrKeyNotFound) {
		row, err = aiInstanceRow{}, nil
	}
	if err != nil {
		return ix, false, true, err
	}
	// While the row is online and has a sender, a record of another sender
	// is refused, as a heartbeat is: it would name the row's account under
	// another identity's key.
	if exists && !owner && s.anothers(row, r.Sender) {
		return ix, false, true, errAIRecordSender
	}
	if !exists {
		row = aiInstanceRow{
			AIInstanceSummary: AIInstanceSummary{ID: id, Instance: r.Instance, Host: r.Host},
			FirstSeen:         r.At,
			RecordTotals:      true,
		}
	}
	if r.Service != "" {
		row.Service = r.Service
	}
	if r.SourceAccount != "" || r.Sender == "" {
		row.SourceAccount = r.SourceAccount
	}
	// The row's sender and account change together: an online row with a
	// sender takes no record of another sender but the instance's owner
	// (above), and one of this process names its own account or none.
	row.Sender = r.Sender
	if r.At.After(row.LastRunAt) {
		row.LastRunAt = r.At
	}
	if r.At.After(row.LastSeen) {
		row.LastSeen = r.At
	}
	// A record newer than the last heartbeat is added to its totals; a
	// row without a heartbeat (HeartbeatAt zero) keeps the totals of its
	// records, so Instances reads the rows alone.
	if r.At.After(row.HeartbeatAt) {
		row.Totals.Add(*r)
	}
	value, err := json.Marshal(r)
	if err != nil {
		return ix, false, true, err
	}
	rowValue, err := json.Marshal(row)
	if err != nil {
		return ix, false, true, err
	}
	size := s.Store.EntrySize(key, len(value)) + s.Store.EntrySize(rowKey, len(rowValue))
	life := s.retention
	if ahead := r.At.Sub(x.now); ahead > collectAhead {
		// One dated ahead lives the retention from its time: the summary
		// reads its hour from the index until then (exactFrom).
		life += min(ahead, maxRecordAhead)
		minute = expiryMinute(uint64(max(x.now.Add(life).Unix(), 1)))
	}
	ix, fits, err = x.add(r, minute, life, 2, size, force)
	if err != nil || !fits {
		return ix, false, fits, err
	}
	if err := tx.PutWithTTL(key, value, life); err != nil {
		return ix, false, true, err
	}
	if err := tx.Put(rowKey, rowValue); err != nil {
		return ix, false, true, err
	}
	return ix, true, true, nil
}

// maxRecordAhead is the most a record's life is prolonged for being dated
// ahead: far more than a clock is wrong by.
const maxRecordAhead = 10 * 365 * 24 * time.Hour

// errAIHeartbeatSender is PutHeartbeat's answer to a heartbeat from
// another sender than the online row's, and errAIRecordSender PutRecord's
// to such a record.
var (
	errAIHeartbeatSender = errors.New("ai usage: heartbeat from another sender than the instance's")
	errAIRecordSender    = errors.New("ai usage: record from another sender than the instance's")
)

// anothers reports whether row is another sender's to report for: it is
// online and has a sender, which is not this one. A record or heartbeat
// without a sender was made in this process (the collector names the sender
// of all that arrives) and is never refused: the instance has moved into the
// process of the admin server, and the row goes with it at once. A refusal
// would lose the record, since a Recorder beside its collector keeps no
// outbox. Nor is the one the host gave the instance's name to refused
// (mayReport), whoever has the row: the callers ask that first.
func (s *AIUsageStore) anothers(row aiInstanceRow, sender string) bool {
	return sender != "" && row.Sender != "" && sender != row.Sender && online(row.AIInstanceSummary, s.now())
}

// PutHeartbeat creates or updates the instance the heartbeat describes.
// LastSeen only moves forward (a late heartbeat never hides a newer run).
// While the row is online and has a sender, a heartbeat of another sender
// is refused with errAIHeartbeatSender; one of this process, which has
// none, takes the row over.
func (s *AIUsageStore) PutHeartbeat(h usage.Heartbeat) error { return s.putHeartbeat(h, false) }

// putHeartbeat is PutHeartbeat; owner is addRecord's.
func (s *AIUsageStore) putHeartbeat(h usage.Heartbeat, owner bool) error {
	if h.Instance == "" {
		return errors.New("ai usage: heartbeat needs instance")
	}
	if h.At.IsZero() {
		h.At = s.now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := aiInstanceID(h.Instance, h.Host)
	row, ok, err := s.getInstance(id)
	if err != nil {
		return err
	}
	if !ok {
		row = aiInstanceRow{
			AIInstanceSummary: AIInstanceSummary{ID: id, Instance: h.Instance, Host: h.Host},
			FirstSeen:         h.At,
		}
	}
	if !owner && s.anothers(row, h.Sender) {
		return errAIHeartbeatSender
	}
	row.Sender = h.Sender
	if h.Service != "" {
		row.Service = h.Service
	}
	row.Version = h.Version
	row.Provider = h.Provider
	row.Model = h.Model
	row.StartedAt = h.StartedAt
	if h.At.After(row.LastSeen) {
		row.LastSeen = h.At
	}
	row.IntervalSeconds = h.IntervalSeconds
	// A heartbeat older than the one already applied must not roll the
	// totals back.
	if !h.At.Before(row.HeartbeatAt) {
		row.Totals = h.Totals
		row.HeartbeatAt = h.At
	}
	if h.SourceAccount != "" || h.Sender == "" {
		row.SourceAccount = h.SourceAccount
	}
	row.HasHeartbeat = true
	return s.Store.PutOne(aiUsageInstancePrefix+id, row)
}

func (s *AIUsageStore) instanceRows() ([]aiInstanceRow, error) {
	var rows []aiInstanceRow
	if err := s.Store.Get(aiUsageInstancePrefix, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// sinceBound is the lowest record key a read of the records at or after
// since needs. Record ids are ULIDs, so key order is time order; a
// record's id may be dated up to collectAhead before its time, so the
// bound is that much earlier, and each record's time is checked again.
// keyAt is the first record key of the millisecond of t, or "" when t has
// none (before the epoch).
func keyAt(t time.Time) string {
	var id ulid.ULID
	if err := id.SetTime(ulid.Timestamp(t)); err != nil {
		return ""
	}
	return aiUsageRecordPrefix + id.String()
}

func sinceBound(since time.Time) string {
	if since.IsZero() {
		return aiUsageRecordPrefix
	}
	t := since.Add(-collectAhead)
	if t.Before(time.UnixMilli(0)) {
		return aiUsageRecordPrefix
	}
	var id ulid.ULID
	if err := id.SetTime(ulid.Timestamp(t)); err != nil {
		return aiUsageRecordPrefix
	}
	return aiUsageRecordPrefix + id.String()
}

// walkRecords calls fn with the stored form of every record whose key is
// at or after from and, unless until is "", before until, oldest first,
// until fn answers stop or an error. Each value is valid only during the
// call.
func (s *AIUsageStore) walkRecords(from, until string, fn func(val []byte) (stop bool, err error)) error {
	return s.walk(from, until, false, fn)
}

// walkNewest is walkRecords newest first, down to from.
func (s *AIUsageStore) walkNewest(from string, fn func(val []byte) (stop bool, err error)) error {
	return s.walk(from, "", true, fn)
}

func (s *AIUsageStore) walk(from, until string, reverse bool, fn func(val []byte) (stop bool, err error)) error {
	return s.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(aiUsageRecordPrefix)
		opts.Reverse = reverse
		// Each value is read once, in place: no copies made ahead.
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		start := []byte(from)
		if reverse {
			// "~" sorts after every ULID character.
			start = []byte(aiUsageRecordPrefix + "~")
		}
		for it.Seek(start); it.Valid(); it.Next() {
			item := it.Item()
			if reverse && string(item.Key()) < from {
				return nil
			}
			if !reverse && until != "" && string(item.Key()) >= until {
				return nil
			}
			var stop bool
			if err := item.Value(func(v []byte) error {
				var err error
				stop, err = fn(v)
				return err
			}); err != nil {
				return err
			}
			if stop {
				return nil
			}
		}
		return nil
	})
}

// countRecordKeys counts the record keys, reading no value.
func (s *AIUsageStore) countRecordKeys() (int, error) {
	n := 0
	err := s.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(aiUsageRecordPrefix)
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			n++
		}
		return nil
	})
	return n, err
}

// Instances returns every known instance sorted by instance then host.
// It reads the instance rows alone. An instance is online when its last
// sign of life is within usage.OfflineAfter heartbeat intervals. An
// instance that has not sent a heartbeat has the totals of the records it
// sent, added as they arrived.
func (s *AIUsageStore) Instances() ([]AIInstanceSummary, error) {
	s.flushQueue()
	rows, err := s.instanceRows()
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]AIInstanceSummary, 0, len(rows))
	for _, row := range rows {
		sum := row.AIInstanceSummary
		sum.Online = online(sum, now)
		sum.Unsigned = s.heardUnsigned(identityKey{sum.SourceAccount, sum.Sender})
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Instance != out[j].Instance {
			return out[i].Instance < out[j].Instance
		}
		return out[i].Host < out[j].Host
	})
	return out, nil
}

// countOldRowsFromRecords gives the instance rows without a heartbeat
// that a version before v0.40.0 wrote (their totals were computed at each
// read, not kept) the totals of their records, once, with one walk.
func (s *AIUsageStore) countOldRowsFromRecords() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.instanceRows()
	if err != nil {
		return 0, err
	}
	old := map[string]*aiInstanceRow{}
	for i := range rows {
		if !rows[i].HasHeartbeat && !rows[i].RecordTotals {
			rows[i].Totals = usage.Totals{}
			old[rows[i].ID] = &rows[i]
		}
	}
	if len(old) == 0 {
		return 0, nil
	}
	err = s.walkRecords(aiUsageRecordPrefix, "", func(v []byte) (bool, error) {
		var r usage.Record
		if json.Unmarshal(v, &r) != nil {
			return false, nil
		}
		if row := old[aiInstanceID(r.Instance, r.Host)]; row != nil {
			row.Totals.Add(r)
		}
		return false, nil
	})
	if err != nil {
		return 0, err
	}
	for _, row := range old {
		row.RecordTotals = true
		if err := s.Store.PutOne(aiUsageInstancePrefix+row.ID, *row); err != nil {
			return 0, err
		}
	}
	return len(old), nil
}

// runFilter is an AIRunQuery's filters as they appear in a stored record:
// "field":value, as json.Marshal writes both. A stored record is the
// json.Marshal of a usage.Record, whose instance, host, account_id and
// model are top-level strings, and inside a JSON string a quote is always
// escaped; so a stored record has the field with that value exactly when
// its bytes contain the pattern.
type runFilter [][]byte

func newRunFilter(q AIRunQuery) runFilter {
	var f runFilter
	for _, c := range []struct{ field, value string }{
		{"instance", q.Instance}, {"host", q.Host}, {"account_id", q.AccountID}, {"model", q.Model},
	} {
		if c.value == "" {
			continue
		}
		v, _ := json.Marshal(c.value)
		f = append(f, append([]byte(`"`+c.field+`":`), v...))
	}
	return f
}

func (f runFilter) matches(stored []byte) bool {
	for _, p := range f {
		if !bytes.Contains(stored, p) {
			return false
		}
	}
	return true
}

// RunsPage returns one page of the records matching q, newest first, and
// whether another match follows it. It walks the records from the newest
// and stops after offset + limit + 1 matches, decoding only the matches of
// the page; filtered by an instance, it walks that instance's keys alone
// (runsByInstance), wherever in time its records are. Limit defaults to
// 100 and is capped at 500.
func (s *AIUsageStore) RunsPage(q AIRunQuery) ([]usage.Record, bool, error) {
	s.flushQueue()
	limit := q.Limit
	if limit <= 0 {
		limit = aiUsageDefaultRunsLimit
	}
	if limit > aiUsageMaxRunsLimit {
		limit = aiUsageMaxRunsLimit
	}
	offset := max(q.Offset, 0)
	filter := newRunFilter(q)
	out := make([]usage.Record, 0, min(limit, 64))
	matched, more := 0, false
	page := func(v []byte) (bool, error) {
		if !filter.matches(v) {
			return false, nil
		}
		matched++
		if matched <= offset {
			return false, nil
		}
		if len(out) == limit {
			more = true
			return true, nil
		}
		var r usage.Record
		if err := json.Unmarshal(v, &r); err != nil {
			return false, err
		}
		out = append(out, r)
		return false, nil
	}
	var err error
	if q.Instance != "" && s.byInstance.Load() {
		// With no other filter, a key of the instance is a match: the
		// matches before the page are counted by their keys.
		onlyInstance := q.Host == "" && q.AccountID == "" && q.Model == ""
		err = s.runsByInstance(q.Instance, func() bool {
			if onlyInstance && matched < offset {
				matched++
				return true
			}
			return false
		}, page)
	} else {
		err = s.walkNewest(aiUsageRecordPrefix, page)
	}
	if err != nil {
		return nil, false, err
	}
	return out, more, nil
}

// runsByInstance calls fn with the stored form of each record of an
// instance, newest first, by the instance's aux keys, until fn answers
// stop or an error. Before it reads a record it asks skip, which may pass
// over it unread. A key whose record has just expired is passed over.
func (s *AIUsageStore) runsByInstance(instance string, skip func() bool, fn func(val []byte) (stop bool, err error)) error {
	prefix := instanceRange(instance)
	return s.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(prefix)
		opts.Reverse = true
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		// "~" sorts after every ULID character.
		for it.Seek([]byte(prefix + "~")); it.Valid(); it.Next() {
			if skip != nil && skip() {
				continue
			}
			id := it.Item().Key()[len(prefix):]
			item, err := txn.Get(append([]byte(aiUsageRecordPrefix), id...))
			if errors.Is(err, badger.ErrKeyNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			var stop bool
			if err := item.Value(func(v []byte) error {
				var err error
				stop, err = fn(v)
				return err
			}); err != nil {
				return err
			}
			if stop {
				return nil
			}
		}
		return nil
	})
}

// countByInstance counts the aux keys of an instance, reading no value.
func (s *AIUsageStore) countByInstance(instance string) (int, error) {
	n := 0
	err := s.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(instanceRange(instance))
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			n++
		}
		return nil
	})
	return n, err
}

// CountRuns counts the records matching q. It answers from the counts the
// store keeps (ai_usage_index.go), and when they cannot answer, by a walk
// (walkCountRuns). Filtered, or while the fill reads the persisted counts
// (a short read), it waits for the fill first.
func (s *AIUsageStore) CountRuns(q AIRunQuery) (int, error) {
	s.flushQueue()
	if len(newRunFilter(q)) > 0 || s.byInstance.Load() {
		// A filtered walk reads every value: wait for the fill instead.
		s.awaitFill()
	}
	if n, ok := s.countedRuns(q); ok {
		return n, nil
	}
	return s.walkCountRuns(q)
}

// fillWait is how long a read that would walk every record waits for the
// fill at the open to end instead: a walk of its own beside the fill reads
// as much and holds as much memory again.
const fillWait = 2 * time.Minute

// awaitFill waits, at most fillWait, for the fill of the indexes to end.
func (s *AIUsageStore) awaitFill() {
	if s.fillDone == nil {
		return
	}
	t := time.NewTimer(fillWait)
	defer t.Stop()
	select {
	case <-s.fillDone:
	case <-t.C:
	}
}

// walkCountRuns counts the records matching q by a walk: of the keys alone
// without a filter or with an instance alone, of the instance's records
// with more filters, and of every record's bytes otherwise, decoding none.
func (s *AIUsageStore) walkCountRuns(q AIRunQuery) (int, error) {
	filter := newRunFilter(q)
	if len(filter) == 0 {
		return s.countRecordKeys()
	}
	n := 0
	count := func(v []byte) (bool, error) {
		if filter.matches(v) {
			n++
		}
		return false, nil
	}
	if q.Instance != "" && s.byInstance.Load() {
		if q.Host == "" && q.AccountID == "" && q.Model == "" {
			return s.countByInstance(q.Instance)
		}
		err := s.runsByInstance(q.Instance, nil, count)
		return n, err
	}
	err := s.walkRecords(aiUsageRecordPrefix, "", count)
	return n, err
}

// Runs returns the records matching q, newest first, and how many match
// in all: RunsPage and CountRuns.
func (s *AIUsageStore) Runs(q AIRunQuery) ([]usage.Record, int, error) {
	recs, _, err := s.RunsPage(q)
	if err != nil {
		return nil, 0, err
	}
	total, err := s.CountRuns(q)
	if err != nil {
		return nil, 0, err
	}
	return recs, total, nil
}

// Summary totals the records at or after since by group: one field or up
// to AIUsageMaxGroupFields of them, comma-separated, each at most once
// (ParseAIUsageGroups). A group's key is its values joined with "|" in the
// order asked; values maps each field to its value. Groups sort by day
// ascending when day is the only field, otherwise by runs, most first,
// then by key. The totals carry the cost of the runs that reported one
// (usage.cost_micros), and apart from it that of the notional records
// (notional_micros).
//
// The whole hours after since whose records the store still holds come
// from the index (ai_usage_index.go); the rest, the part of an hour after
// since and the hours whose records may have begun to expire, from a walk
// of the records from since on. Until the index is filled it waits for
// the fill, at most fillWait, and then walks all of it.
func (s *AIUsageStore) Summary(since time.Time, group string) ([]AIUsageGroup, error) {
	return s.SummaryBetween(since, time.Time{}, group)
}

// SummaryBetween is Summary of the records from since and before until (a
// zero until is no end). The whole hours between them come from the
// index; the part of an hour at either end from walks of the records.
func (s *AIUsageStore) SummaryBetween(since, until time.Time, group string) ([]AIUsageGroup, error) {
	fields, err := ParseAIUsageGroups(group)
	if err != nil {
		return nil, err
	}
	s.flushQueue()
	groups := map[string]*AIUsageGroup{}
	fromHour := hourOf(since)
	if !since.Equal(time.Unix(fromHour*3600, 0)) {
		fromHour++
	}
	fromHour = max(fromHour, s.exactFrom(s.now()))
	// toHour is the first hour past the whole hours before until: the
	// hour until falls in is walked.
	var toHour int64
	if !until.IsZero() {
		toHour = hourOf(until)
	}
	s.awaitFill()
	keyOf := make([]func(usage.Record) string, len(fields))
	for i, f := range fields {
		keyOf[i] = aiUsageGroupValue[f]
	}
	values := make([]string, len(fields))
	// walk adds the records from lo and before hi (zero: no end), read
	// from the keys about them.
	walk := func(lo, hi time.Time) error {
		end := ""
		if !hi.IsZero() {
			end = keyAt(hi.Add(collectAhead))
		}
		return s.walkRecords(sinceBound(lo), end, func(v []byte) (bool, error) {
			var r usage.Record
			if err := json.Unmarshal(v, &r); err != nil {
				return false, err
			}
			if r.At.Before(lo) || (!hi.IsZero() && !r.At.Before(hi)) {
				return false, nil
			}
			for i, f := range keyOf {
				values[i] = f(r)
			}
			var t usage.Totals
			t.Add(r)
			addGroup(groups, fields, values, t, r.At, r.At)
			return false, nil
		})
	}
	indexed := (toHour == 0 || toHour > fromHour) && s.indexedSummary(fromHour, toHour, fields, groups)
	if indexed {
		err = walk(since, time.Unix(fromHour*3600, 0))
		if err == nil && toHour != 0 {
			err = walk(time.Unix(toHour*3600, 0), until)
		}
	} else {
		err = walk(since, until)
	}
	if err != nil {
		return nil, err
	}
	out := make([]AIUsageGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	byDay := len(fields) == 1 && fields[0] == AIUsageGroupDay
	sort.Slice(out, func(i, j int) bool {
		if !byDay && out[i].Totals.Runs != out[j].Totals.Runs {
			return out[i].Totals.Runs > out[j].Totals.Runs
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// addGroup adds totals of records from first to last to the group of the
// given values of fields.
func addGroup(groups map[string]*AIUsageGroup, fields, values []string, t usage.Totals, first, last time.Time) {
	k := strings.Join(values, "|")
	g := groups[k]
	if g == nil {
		g = &AIUsageGroup{Key: k, Values: make(map[string]string, len(fields)), FirstAt: first, LastAt: last}
		for i, f := range fields {
			g.Values[f] = values[i]
		}
		groups[k] = g
	}
	mergeTotals(&g.Totals, t)
	if first.Before(g.FirstAt) {
		g.FirstAt = first
	}
	if last.After(g.LastAt) {
		g.LastAt = last
	}
}

// AISessionSpend is what one client session spent through the model
// gateway: the records of one identity that carry one session id (Claude
// Code's x-claude-code-session-id, or X-Gateway-Session).
type AISessionSpend struct {
	SessionID string `json:"session_id"`
	// Identity is the caller, as the summary by identity names it: the
	// record's own word (RunRecord.UserID) for the gateway of the
	// installation, under the account and the key it came from for any other
	// sender. A session id is the client's, so sessions are kept apart by
	// identity as well.
	Identity string `json:"identity"`
	// AccountID is the caller's account, and another sender's own.
	AccountID string `json:"account_id,omitempty"`
	// Aliases are the gateway aliases the session called, sorted.
	Aliases []string `json:"aliases"`
	// Agents counts the distinct agent ids (RunRecord.AgentID) in the
	// session; zero when the client names none.
	Agents    int       `json:"agents"`
	Calls     int64     `json:"calls"`
	Errors    int64     `json:"errors"`
	Usage     ai.Usage  `json:"usage"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// AISessionQuery filters AIUsageStore.Sessions. Empty fields match all.
type AISessionQuery struct {
	// Since drops records before it, Until (when set) those from it on.
	Since    time.Time
	Until    time.Time
	Identity string
	// Limit caps the answer: at most aiUsageMaxSessions, which is also
	// the default.
	Limit int
}

// Sessions totals the model gateway's records that carry a session id by
// identity and session, newest last call first, at most q.Limit of them.
// Records of other instances and gateway calls without a session id are
// not counted. One that arrived from another sender than the gateway of the
// installation is a session of that sender's, as in Summary, whatever caller
// it names.
func (s *AIUsageStore) Sessions(q AISessionQuery) ([]AISessionSpend, error) {
	type key struct{ identity, session string }
	type acc struct {
		AISessionSpend
		aliases map[string]bool
		agents  map[string]bool
	}
	sessions := map[key]*acc{}
	s.flushQueue()
	// Only the gateway's records with a session id, of the identity asked
	// for, are decoded: the others are told by their bytes, as runFilter
	// tells them (a top-level string field with a value is in the stored
	// bytes exactly when the pattern is).
	gatewayOnly, _ := json.Marshal(gateway.UsageInstance)
	match := runFilter{append([]byte(`"instance":`), gatewayOnly...)}
	accountOf, identityOf := aiUsageGroupValue[AIUsageGroupAccount], aiUsageGroupValue[AIUsageGroupIdentity]
	// The identity of a record of another sender is not in its bytes in one
	// piece ({source_account}/{sender}/{user_id}).
	if q.Identity != "" && !strings.Contains(q.Identity, "/") {
		id, _ := json.Marshal(q.Identity)
		match = append(match, append([]byte(`"user_id":`), id...))
	}
	noSession := []byte(`"session_id":""`)
	end := ""
	if !q.Until.IsZero() {
		end = keyAt(q.Until.Add(collectAhead))
	}
	err := s.walkRecords(sinceBound(q.Since), end, func(v []byte) (bool, error) {
		if !match.matches(v) || bytes.Contains(v, noSession) {
			return false, nil
		}
		var r usage.Record
		if err := json.Unmarshal(v, &r); err != nil {
			return false, err
		}
		if r.Instance != gateway.UsageInstance || r.SessionID == "" || r.At.Before(q.Since) || (!q.Until.IsZero() && !r.At.Before(q.Until)) {
			return false, nil
		}
		identity := identityOf(r)
		if q.Identity != "" && identity != q.Identity {
			return false, nil
		}
		k := key{identity, r.SessionID}
		a := sessions[k]
		if a == nil {
			a = &acc{
				AISessionSpend: AISessionSpend{SessionID: r.SessionID, Identity: identity, AccountID: accountOf(r), FirstSeen: r.At, LastSeen: r.At},
				aliases:        map[string]bool{},
				agents:         map[string]bool{},
			}
			sessions[k] = a
		}
		a.Calls++
		if r.Error != "" {
			a.Errors++
		}
		u := r.Usage
		if r.Notional {
			// Never money spent, as in usage.Totals.
			u.CostMicros, u.CostReported = 0, false
		}
		a.Usage.Add(u)
		if r.Alias != "" {
			a.aliases[r.Alias] = true
		}
		if r.AgentID != "" {
			a.agents[r.AgentID] = true
		}
		if r.At.Before(a.FirstSeen) {
			a.FirstSeen = r.At
		}
		if r.At.After(a.LastSeen) {
			a.LastSeen = r.At
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]AISessionSpend, 0, len(sessions))
	for _, a := range sessions {
		sp := a.AISessionSpend
		sp.Aliases = make([]string, 0, len(a.aliases))
		for alias := range a.aliases {
			sp.Aliases = append(sp.Aliases, alias)
		}
		sort.Strings(sp.Aliases)
		sp.Agents = len(a.agents)
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		if out[i].Identity != out[j].Identity {
			return out[i].Identity < out[j].Identity
		}
		return out[i].SessionID < out[j].SessionID
	})
	limit := q.Limit
	if limit <= 0 || limit > aiUsageMaxSessions {
		limit = aiUsageMaxSessions
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// AIUsageMaxGroupFields is how many fields a summary may group by.
const AIUsageMaxGroupFields = 8

// aiUsageGroupFields are the fields a summary groups by, in the order the
// error names them.
var aiUsageGroupFields = []string{
	AIUsageGroupInstance, AIUsageGroupModel, AIUsageGroupAccount, AIUsageGroupDay, AIUsageGroupIdentity,
	AIUsageGroupAlias, AIUsageGroupOperation, AIUsageGroupProvider, AIUsageGroupSender,
	AIUsageGroupOnBehalfAccount, AIUsageGroupOnBehalfUser,
}

// errAIUsageGroup reports a grouping that is not one to eight known
// fields, each named once.
var errAIUsageGroup = errors.New("group must be one to 8 of instance, model, account, day, identity, alias, operation, provider, sender, on_behalf_account and on_behalf_user, comma-separated, each at most once")

// ParseAIUsageGroups splits a summary's group, one field or a
// comma-separated list of up to AIUsageMaxGroupFields, each named at most
// once, into its fields.
func ParseAIUsageGroups(group string) ([]string, error) {
	fields := strings.Split(group, ",")
	if len(fields) > AIUsageMaxGroupFields {
		return nil, errAIUsageGroup
	}
	seen := map[string]bool{}
	for _, f := range fields {
		if _, ok := aiUsageGroupValue[f]; !ok || seen[f] {
			return nil, errAIUsageGroup
		}
		seen[f] = true
	}
	return fields, nil
}

// aiUsageGroupValue is each group field's value of a record.
var aiUsageGroupValue = map[string]func(usage.Record) string{
	AIUsageGroupInstance: func(r usage.Record) string { return aiInstanceID(r.Instance, r.Host) },
	AIUsageGroupModel:    func(r usage.Record) string { return r.Model },
	// A record that arrived from another process counts under the account it
	// came from, whatever account it names, but for one of the
	// installation's gateway, which has no source account (collectFrom).
	AIUsageGroupAccount: func(r usage.Record) string {
		if r.SourceAccount != "" {
			return r.SourceAccount
		}
		return r.AccountID
	},
	AIUsageGroupDay: func(r usage.Record) string { return r.At.UTC().Format("2006-01-02") },
	// The identity such a record names is its publisher's word: it is
	// counted apart, under the account and the key it came from
	// ({source_account}/{sender}/{user_id}).
	AIUsageGroupIdentity: func(r usage.Record) string {
		if r.Sender != "" && r.SourceAccount != "" {
			return r.SourceAccount + "/" + r.Sender + "/" + r.UserID
		}
		return r.UserID
	},
	AIUsageGroupAlias:     func(r usage.Record) string { return r.Alias },
	AIUsageGroupOperation: func(r usage.Record) string { return r.Operation },
	AIUsageGroupProvider:  func(r usage.Record) string { return r.Provider },
	AIUsageGroupSender:    func(r usage.Record) string { return r.Sender },

	AIUsageGroupOnBehalfAccount: func(r usage.Record) string { return r.OnBehalfAccount },
	AIUsageGroupOnBehalfUser:    func(r usage.Record) string { return r.OnBehalfUser },
}

// PruneInstances removes instances not seen for AIInstancePruneAfter and
// returns how many it removed.
func (s *AIUsageStore) PruneInstances() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.instanceRows()
	if err != nil {
		return 0, err
	}
	cutoff := s.now().Add(-AIInstancePruneAfter)
	var keys [][]byte
	for _, row := range rows {
		seen := row.LastSeen
		if seen.IsZero() {
			seen = row.FirstSeen
		}
		if seen.Before(cutoff) {
			keys = append(keys, []byte(aiUsageInstancePrefix+row.ID))
		}
	}
	if len(keys) == 0 {
		return 0, nil
	}
	return len(keys), s.Store.DeleteKeys(keys)
}

// StartGC prunes silent instances and runs value-log garbage collection
// (which reclaims expired records) once a day until stop is closed.
func (s *AIUsageStore) StartGC(stop <-chan struct{}) {
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if n, err := s.PruneInstances(); err != nil {
					s.log.ErrorE().Err(err).Msg("ai usage store: prune instances failed")
				} else if n > 0 {
					s.log.InfoE().Int("removed", n).Msg("ai usage store: pruned silent instances")
				}
				_ = s.Store.GarbageCollection()
			case <-stop:
				return
			}
		}
	}()
}

// maxCollectedUsageBytes is the largest usage message the collector
// takes; a larger one is dropped, never cut.
const maxCollectedUsageBytes = 8192

// handleAIUsageMessage stores one message from usage.SubjectWildcard that
// arrived in the given account from the sender its subject names
// (collectMsg), as the hub decides it:
//
//   - the subject is sys.ai.{usage|heartbeat}.{instance}.{publicKey},
//     and its instance is the message's;
//   - the message is at most 8,192 bytes and decodes;
//   - per sender at most 50 messages a second (a burst of 1,000), per
//     account 500;
//   - an instance reserved by an in-process Recorder is not taken, and one
//     the host named a holder for, as the model gateway's, from that holder
//     alone (mayReport);
//   - a record's id is a ULID, and neither it nor its time is more than a
//     minute ahead of the arrival, nor its time older than the retention;
//     the id's time is within a minute of the record's time (decode);
//     a heartbeat is not dated more than a minute ahead;
//   - source_account is the arrival account and sender the subject's key.
//
// What it drops it counts for the drop report and answers as an error.
func (s *AIUsageStore) handleAIUsageMessage(accountID, subject string, data []byte) error {
	kind, sender, reason, err := s.collect(accountID, subject, data, false)
	if reason != "" {
		return s.gate.drop(accountID, sender, kind, reason)
	}
	return err
}

// collectFrom is collect for a message whose sender is known, which came
// with its own bearer: the subject must name its key. vouched is a sender
// that knows its callers: the model gateway of the installation, which found
// each of them by the admin server (CapabilityGatewayKeys). Its records count
// under the account and the identity they name, as those of a gateway in the
// admin server's process do; the sender is kept.
func (s *AIUsageStore) collectFrom(accountID, publicKey, subject string, data []byte, vouched bool) (kind, sender, reason string, err error) {
	if publicKey == "" || !strings.HasSuffix(subject, "."+publicKey) {
		return collectKindUsage, publicKey, dropSubject, nil
	}
	return s.collect(accountID, subject, data, vouched)
}

// collect stores one message as handleAIUsageMessage describes. reason is
// why it was not taken, "" when it was, or was before; err is a store that
// failed. It counts nothing.
func (s *AIUsageStore) collect(accountID, subject string, data []byte, vouched bool) (kind, sender, reason string, err error) {
	kind = collectKindUsage
	instance, sender, ok := parseCollectSubject(subject, usage.SubjectPrefix+".usage")
	if !ok {
		kind = collectKindHeartbeat
		instance, sender, ok = parseCollectSubject(subject, usage.SubjectPrefix+".heartbeat")
	}
	if !ok {
		if !strings.HasPrefix(subject, usage.SubjectPrefix+".heartbeat.") {
			kind = collectKindUsage
		}
		return kind, "", dropSubject, nil
	}
	if len(data) > maxCollectedUsageBytes {
		return kind, sender, dropSize, nil
	}
	// The rate before the decode, as the log collector does.
	now := s.now()
	if !s.gate.allow(accountID, sender, now) {
		return kind, sender, dropRate, nil
	}
	var r usage.Record
	var h usage.Heartbeat
	if kind == collectKindUsage {
		err = json.Unmarshal(data, &r)
	} else {
		err = json.Unmarshal(data, &h)
	}
	if err != nil {
		return kind, sender, dropDecode, nil
	}
	if (kind == collectKindUsage && r.Instance != instance) || (kind == collectKindHeartbeat && h.Instance != instance) {
		return kind, sender, dropSubject, nil
	}
	owner, taken := s.mayReport(instance, accountID, sender)
	if !taken {
		return kind, sender, dropReserved, nil
	}
	ahead := now.Add(collectAhead)
	if kind == collectKindHeartbeat {
		if h.At.After(ahead) {
			return kind, sender, dropAhead, nil
		}
		h.SourceAccount = accountID
		h.Sender = sender
		if err := s.putHeartbeat(h, owner); err != nil {
			if errors.Is(err, errAIHeartbeatSender) {
				return kind, sender, dropSender, nil
			}
			return kind, sender, "", err
		}
		return kind, sender, "", nil
	}
	id, err := ulid.ParseStrict(r.ID)
	if err != nil || id.String() != r.ID {
		return kind, sender, dropDecode, nil
	}
	if ulid.Time(id.Time()).After(ahead) || r.At.After(ahead) {
		return kind, sender, dropAhead, nil
	}
	if r.At.Before(now.Add(-s.retention)) {
		return kind, sender, dropOld, nil
	}
	// The reads find a record by its id and count it by its time: the two
	// must agree.
	if !idAgrees(id, r.At) {
		return kind, sender, dropDecode, nil
	}
	r.SourceAccount = accountID
	if vouched && r.AccountID != "" {
		r.SourceAccount = ""
	}
	r.Sender = sender
	if _, err := s.addRecord(r, owner); err != nil {
		if errors.Is(err, errAIRecordSender) {
			return kind, sender, dropSender, nil
		}
		return kind, sender, "", err
	}
	return kind, sender, "", nil
}
