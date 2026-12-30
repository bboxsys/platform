package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
	"github.com/rs/zerolog"
)

const logKeyPrefix = "log:"

// logKeyEnd is the first key past every log key.
const logKeyEnd = "log;"

// DefaultLogMaxBytes bounds the bytes of a log store's entries when its
// options name no bound: 256 MiB.
const DefaultLogMaxBytes int64 = 256 << 20

// DefaultLogMaxEntries bounds the entries of a log store whose options
// name no bound.
const DefaultLogMaxEntries = 100000

const (
	// logPruneEveryInserts and logPruneEveryBytes: a prune runs after
	// whichever of the two comes first since the last one.
	logPruneEveryInserts = 1000
	logPruneEveryBytes   = 16 << 20
	// logOpenAhead is how far past the open an entry's id may be dated
	// before the open's sweep deletes it.
	logOpenAhead = time.Minute
)

// LogStoreOptions bound a log store. Zero or less means the default.
type LogStoreOptions struct {
	// MaxEntries bounds the number of entries (DefaultLogMaxEntries).
	MaxEntries int
	// MaxBytes bounds the bytes of the entries, key plus value
	// (DefaultLogMaxBytes).
	MaxBytes int64
}

// LogStore is a separate BadgerDB store for log entries with rolling
// buffer behavior. It is bounded in entries and in bytes: it counts both
// (a keys-only pass at open, an addition on each write, a subtraction on
// each prune), and a prune deletes the oldest keys until the store is at
// or under 90% of both bounds. Reads walk the keys in order and decode
// one entry at a time, stopping once they have their page.
type LogStore struct {
	*store.Store
	log        *logger.Logger
	mu         sync.Mutex // serializes prunes
	maxEntries atomic.Int64
	maxBytes   atomic.Int64

	entries atomic.Int64 // entries in the store
	bytes   atomic.Int64 // their bytes, key plus value

	sinceInserts atomic.Int64 // writes since the last prune was scheduled
	sinceBytes   atomic.Int64 // bytes written since then
	pruning      atomic.Bool  // a prune goroutine runs
	pruneAgain   atomic.Bool  // a prune was asked for while one ran
	pruneMu      sync.Mutex   // guards closed and the start of a prune goroutine
	pruneWG      sync.WaitGroup
	closed       bool

	// gate holds the collector's rate buckets and uncounted drops, and
	// forged the buckets of the signature checks that failed.
	gate, forged *collectGate
	// senders tells whose a public key is; nil without an admin server.
	// signing are the identities that have signed a line to this process
	// (senderRefusal).
	senders   identityLookup
	signingMu sync.Mutex
	signing   map[identityKey]struct{}
	// now is the collector's clock: the stamp and the id of an entry.
	now func() time.Time
	// idMu guards entropy, which keeps ids of one millisecond in order.
	idMu    sync.Mutex
	entropy *ulid.MonotonicEntropy
}

// LogQuery defines filters for querying log entries.
type LogQuery struct {
	Limit   int    `json:"limit"`
	Offset  int    `json:"offset"`
	Service string `json:"service"`
	Host    string `json:"host"` // Exact match on the publishing node's hostname
	Level   string `json:"level"`
	// Account is an exact match on the account the entry arrived in.
	Account string `json:"account"`
	Search  string `json:"search"`   // Substring match on message
	SortDir string `json:"sort_dir"` // "asc" or "desc" (default desc = newest first)
	// Since and Until bound the entry timestamp (inclusive); a zero time
	// leaves that end open.
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// filtered reports whether the query narrows the entries at all.
func (q *LogQuery) filtered() bool {
	return q != nil && (q.Service != "" || q.Host != "" || q.Level != "" || q.Account != "" || q.Search != "" || !q.Since.IsZero() || !q.Until.IsZero())
}

// NewLogStore creates a new LogStore backed by BadgerDB at the given
// location, bounded to maxEntries entries and DefaultLogMaxBytes.
func NewLogStore(location string, maxEntries int, log *logger.Logger) (*LogStore, error) {
	return NewLogStoreWithOptions(location, LogStoreOptions{MaxEntries: maxEntries}, log)
}

// NewLogStoreWithOptions creates a new LogStore backed by BadgerDB at the
// given location with the bounds of o. Opening counts the store's entries
// and bytes in one keys-only pass, which also deletes the keys whose id is
// not a ULID or is dated more than a minute after the open.
func NewLogStoreWithOptions(location string, o LogStoreOptions, log *logger.Logger) (*LogStore, error) {
	if o.MaxEntries <= 0 {
		o.MaxEntries = DefaultLogMaxEntries
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultLogMaxBytes
	}
	st, err := store.NewStore(&store.Options{
		Location:    location,
		Application: "blackbox",
		Component:   "log_store",
	})
	if err != nil {
		return nil, err
	}
	ls := &LogStore{
		Store:   st,
		log:     log,
		gate:    newCollectGate(logCollectLimits),
		forged:  newCollectGate(logForgedLimits),
		now:     time.Now,
		entropy: ulid.Monotonic(rand.Reader, 0),
	}
	ls.maxEntries.Store(int64(o.MaxEntries))
	ls.maxBytes.Store(o.MaxBytes)
	if err := ls.open(); err != nil {
		_ = st.Close()
		return nil, err
	}
	if err := ls.Prune(); err != nil { // bounds lowered since the last run
		_ = st.Close()
		return nil, err
	}
	return ls, nil
}

// InitLogStoreWithOptions initializes the admin server's log store with
// the bounds of o.
func (adminServer *AdminServer) InitLogStoreWithOptions(location string, o LogStoreOptions) error {
	ls, err := NewLogStoreWithOptions(location, o, adminServer.Logger)
	if err != nil {
		return err
	}
	ls.senders = adminServer.st
	adminServer.logStore = ls
	adminServer.logStopChan = make(chan struct{})
	ls.StartGC(adminServer.logStopChan)
	adminServer.Logger.InfoE().Str("location", location).Int64("maxEntries", ls.maxEntries.Load()).Int64("maxBytes", ls.maxBytes.Load()).Msg("log store initialized")
	return nil
}

// canonicalLogID reports whether id is a ULID as the store writes them
// (upper case) and returns its time in Unix milliseconds.
func canonicalLogID(id string) (uint64, bool) {
	u, err := ulid.ParseStrict(id)
	if err != nil || u.String() != id {
		return 0, false
	}
	return u.Time(), true
}

// open counts the store and deletes what no collector writes: an id that
// is not a ULID, or one dated more than logOpenAhead after now.
func (ls *LogStore) open() error {
	limit := uint64(time.Now().Add(logOpenAhead).UnixMilli())
	var n, b int64
	var stray [][]byte
	err := ls.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		prefix := []byte(logKeyPrefix)
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			item := it.Item()
			if ms, ok := canonicalLogID(string(item.Key()[len(prefix):])); !ok || ms > limit {
				stray = append(stray, item.KeyCopy(nil))
				continue
			}
			n++
			b += item.EstimatedSize()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(stray) > 0 {
		if err := ls.Store.DeleteKeys(stray); err != nil {
			return err
		}
	}
	ls.entries.Store(n)
	ls.bytes.Store(b)
	ls.log.InfoE().Int64("entries", n).Int64("bytes", b).Int("removed", len(stray)).Msg("log store opened")
	return nil
}

// Size returns the entries of the store and their bytes, key plus value,
// as the store counts them.
func (ls *LogStore) Size() (entries int64, bytes int64) {
	return ls.entries.Load(), ls.bytes.Load()
}

// PutLogEntry stores a log entry and schedules a prune after every
// logPruneEveryInserts writes or logPruneEveryBytes written, and whenever
// the store is over a bound.
func (ls *LogStore) PutLogEntry(entry *logentry.LogEntry) error {
	value, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	key := logKeyPrefix + entry.ID
	var replaced int64
	existed := false
	// Through the store, so that its num_keys counts the entry while
	// Badger holds it in a memory table.
	err = ls.Store.Update(func(tx *store.Tx) error {
		replaced, existed = 0, false
		old, err := tx.Get(key)
		switch {
		case err == nil:
			replaced, existed = int64(len(key)+len(old)), true
		case !errors.Is(err, badger.ErrKeyNotFound):
			return err
		}
		return tx.Put(key, value)
	})
	if err != nil {
		return err
	}
	size := int64(len(key) + len(value))
	if !existed {
		ls.entries.Add(1)
	}
	ls.bytes.Add(size - replaced)

	inserts := ls.sinceInserts.Add(1)
	written := ls.sinceBytes.Add(size)
	if inserts >= logPruneEveryInserts || written >= logPruneEveryBytes {
		ls.sinceInserts.Store(0)
		ls.sinceBytes.Store(0)
		ls.schedulePrune()
	} else if ls.bytes.Load() > ls.maxBytes.Load() || ls.entries.Load() > ls.maxEntries.Load() {
		ls.schedulePrune() // over a bound between two scheduled prunes
	}
	return nil
}

// schedulePrune runs Prune on a goroutine of its own, one at a time: a
// prune asked for while one runs runs once more after it.
func (ls *LogStore) schedulePrune() {
	if !ls.pruning.CompareAndSwap(false, true) {
		ls.pruneAgain.Store(true)
		return
	}
	ls.pruneMu.Lock()
	defer ls.pruneMu.Unlock()
	if ls.closed {
		ls.pruning.Store(false)
		return
	}
	ls.pruneWG.Add(1)
	go func() {
		defer ls.pruneWG.Done()
		for {
			ls.pruneAgain.Store(false)
			if err := ls.Prune(); err != nil {
				ls.log.ErrorE().Err(err).Msg("log store prune error")
			}
			if !ls.pruneAgain.Load() {
				break
			}
		}
		ls.pruning.Store(false)
		if ls.pruneAgain.Load() {
			ls.schedulePrune()
		}
	}()
}

// Close waits for a running prune, and the one asked for meanwhile, and
// closes the store.
func (ls *LogStore) Close() error {
	ls.pruneMu.Lock()
	ls.closed = true
	ls.pruneMu.Unlock()
	ls.pruneWG.Wait()
	return ls.Store.Close()
}

// logEntryHead is what the filters and the summary read of an entry;
// decoding it leaves the fields alone.
type logEntryHead struct {
	Timestamp int64  `json:"timestamp"`
	Service   string `json:"service"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Component string `json:"component"`
	Hostname  string `json:"hostname"`
	Account   string `json:"account"`
}

// logMatcher is a query made ready for a walk.
type logMatcher struct {
	q           *LogQuery
	sinceMS     int64
	untilMS     int64
	searchLower string
	// minLevel is the least severity an entry needs when the query names
	// a level zerolog knows: that level and every one above it pass.
	// levelSet is false for no level; a level zerolog does not know
	// matches by name alone.
	minLevel zerolog.Level
	levelSet bool
	// rawSearch is the search as it must appear in an entry's JSON when
	// the message holds it: set only when JSON never escapes any of its
	// characters, so a value without it cannot match.
	rawSearch []byte
}

func newLogMatcher(q *LogQuery) *logMatcher {
	if q == nil {
		q = &LogQuery{}
	}
	m := &logMatcher{q: q, searchLower: strings.ToLower(q.Search)}
	if q.Level != "" {
		if l, err := zerolog.ParseLevel(q.Level); err == nil && l != zerolog.NoLevel {
			m.minLevel, m.levelSet = l, true
		}
	}
	if !q.Since.IsZero() {
		m.sinceMS = q.Since.UnixMilli()
	}
	if !q.Until.IsZero() {
		m.untilMS = q.Until.UnixMilli()
	}
	if m.searchLower != "" && plainJSON(m.searchLower) {
		m.rawSearch = []byte(m.searchLower)
	}
	return m
}

// plainJSON reports whether s is printable ASCII that encoding/json and
// zerolog write as it is.
func plainJSON(s string) bool {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c < 0x20 || c >= 0x7f, c == '"', c == '\\', c == '<', c == '>', c == '&':
			return false
		}
	}
	return true
}

// containsFold reports whether b holds sub (lower case ASCII) as
// strings.ToLower would find it, allocating nothing: an ASCII letter in any
// case, and also the two characters outside ASCII that ToLower folds into
// it, U+0130 for 'i' and U+212A (KELVIN SIGN) for 'k', as their UTF-8 bytes.
func containsFold(b, sub []byte) bool {
	if len(sub) == 0 {
		return true
	}
	first := sub[0]
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first && !(first == 'i' && c == foldDottedI[0]) && !(first == 'k' && c == foldKelvin[0]) {
			continue
		}
		if hasFoldPrefix(b[i:], sub) {
			return true
		}
	}
	return false
}

// hasFoldPrefix reports whether b begins with sub as containsFold matches it.
func hasFoldPrefix(b, sub []byte) bool {
	p := 0
	for _, want := range sub {
		if p >= len(b) {
			return false
		}
		c := b[p]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		switch {
		case c == want:
			p++
		case want == 'i' && bytes.HasPrefix(b[p:], foldDottedI):
			p += len(foldDottedI)
		case want == 'k' && bytes.HasPrefix(b[p:], foldKelvin):
			p += len(foldKelvin)
		default:
			return false
		}
	}
	return true
}

// foldDottedI and foldKelvin are the UTF-8 of the only characters outside
// ASCII that strings.ToLower folds into ASCII: U+0130 into 'i' and U+212A
// into 'k'. TestContainsFoldKnowsEveryFoldIntoASCII holds the list.
var (
	foldDottedI = []byte("\u0130")
	foldKelvin  = []byte("\u212a")
)

// keyBounds are the first and the last key a walk for m may visit.
func (m *logMatcher) keyBounds() (lo, hi []byte) {
	lo, hi = []byte(logKeyPrefix), []byte(logKeyEnd)
	if !m.q.Since.IsZero() {
		if ms := m.sinceMS; ms > 0 && uint64(ms) <= ulid.MaxTime() {
			var u ulid.ULID
			_ = u.SetTime(uint64(ms))
			lo = []byte(logKeyPrefix + u.String())
		}
	}
	if !m.q.Until.IsZero() {
		ms := max(m.untilMS, 0)
		if uint64(ms) <= ulid.MaxTime() {
			var u ulid.ULID
			_ = u.SetTime(uint64(ms))
			_ = u.SetEntropy([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
			hi = []byte(logKeyPrefix + u.String())
		}
	}
	return lo, hi
}

// match reports whether the head of an entry passes the filters.
func (m *logMatcher) match(e *logEntryHead) bool {
	q := m.q
	if m.sinceMS != 0 && e.Timestamp < m.sinceMS {
		return false
	}
	if m.untilMS != 0 && e.Timestamp > m.untilMS {
		return false
	}
	if q.Service != "" && e.Service != q.Service {
		return false
	}
	if q.Host != "" && e.Hostname != q.Host {
		return false
	}
	if q.Level != "" && !m.levelPasses(e.Level) {
		return false
	}
	if q.Account != "" && e.Account != q.Account {
		return false
	}
	if q.Search != "" && !strings.Contains(strings.ToLower(e.Message), m.searchLower) {
		return false
	}
	return true
}

// levelPasses reports whether an entry's level is the query's or above
// it: warn passes warn, error, fatal and panic. An entry whose level
// zerolog does not know passes only a query that names it exactly.
func (m *logMatcher) levelPasses(level string) bool {
	if !m.levelSet {
		return level == m.q.Level
	}
	l, err := zerolog.ParseLevel(level)
	if err != nil || level == "" {
		return false
	}
	return l >= m.minLevel
}

// walk visits the entries that match q in key order (newest first unless
// q.SortDir is "asc"), decoding one at a time, until visit returns false.
// visit gets the entry's head and its raw value, valid only during the
// call. walk reports whether it reached the end of the range.
func (ls *LogStore) walk(q *LogQuery, visit func(head *logEntryHead, raw []byte) (bool, error)) (bool, error) {
	m := newLogMatcher(q)
	lo, hi := m.keyBounds()
	desc := q == nil || q.SortDir != "asc"
	end := true
	err := ls.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		opts.Reverse = desc
		opts.Prefix = []byte(logKeyPrefix)
		it := txn.NewIterator(opts)
		defer it.Close()
		if desc {
			it.Seek(hi)
		} else {
			it.Seek(lo)
		}
		for ; it.Valid(); it.Next() {
			item := it.Item()
			k := item.Key()
			if bytes.Compare(k, lo) < 0 || bytes.Compare(k, hi) > 0 {
				if desc == (bytes.Compare(k, lo) < 0) {
					break // past the far end of the range
				}
				continue
			}
			var head logEntryHead
			more := true
			err := item.Value(func(raw []byte) error {
				if m.rawSearch != nil && !containsFold(raw, m.rawSearch) {
					return nil
				}
				if err := json.Unmarshal(raw, &head); err != nil {
					return nil // an entry that does not decode matches nothing
				}
				if !m.match(&head) {
					return nil
				}
				var err error
				more, err = visit(&head, raw)
				return err
			})
			if err != nil {
				return err
			}
			if !more {
				end = false
				return nil
			}
		}
		return nil
	})
	return end, err
}

// GetLogEntries returns the entries matching the query, newest first
// unless query.SortDir is "asc", from query.Offset and at most
// query.Limit of them (every one when Limit is zero or less). It walks the
// store in key order and stops once it has the page. The count it returns
// is the matches the walk saw: every match when the walk reached the end
// of the range before the page was full, otherwise Offset plus Limit.
func (ls *LogStore) GetLogEntries(query *LogQuery) ([]logentry.LogEntry, int, error) {
	if query == nil {
		query = &LogQuery{}
	}
	out := []logentry.LogEntry{}
	seen := 0
	_, err := ls.walk(query, func(_ *logEntryHead, raw []byte) (bool, error) {
		var e logentry.LogEntry
		if seen >= query.Offset {
			if err := json.Unmarshal(raw, &e); err != nil {
				return true, nil
			}
			out = append(out, e)
		}
		seen++
		return query.Limit <= 0 || len(out) < query.Limit, nil
	})
	if err != nil {
		return nil, 0, err
	}
	return out, seen, nil
}

// GetLogEntriesCount returns the total count of log entries matching optional filters.
func (ls *LogStore) GetLogEntriesCount(query *LogQuery) (int, error) {
	if !query.filtered() {
		// Fast path: count all entries without deserializing
		count, err := ls.Store.GetCount(&store.Query{
			Prefix: "log",
		})
		return count, err
	}
	n := 0
	_, err := ls.walk(query, func(*logEntryHead, []byte) (bool, error) {
		n++
		return true, nil
	})
	return n, err
}

// LogBucket is one group of a log summary.
type LogBucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// LogSummaryFields are the fields GetLogSummary groups by.
var LogSummaryFields = []string{"service", "host", "level", "component", "message", "account"}

// errLogCursor is LogEntriesAfter's error for a cursor it did not answer.
var errLogCursor = errors.New("log cursor: not an entry id")

// errUnknownSummaryField is GetLogSummary's error for a field not in
// LogSummaryFields; it does not repeat the field it was given.
var errUnknownSummaryField = errors.New("unknown field: use one of " + strings.Join(LogSummaryFields, ", "))

// GetLogSummary counts the entries matching query grouped by one field,
// largest group first (ties by key), at most limit groups when limit is
// positive. It is the one-call answer to "which messages are most
// common" that paging through the list cannot give cheaply.
func (ls *LogStore) GetLogSummary(query *LogQuery, by string, limit int) ([]LogBucket, error) {
	key := func(e *logEntryHead) string {
		switch by {
		case "service":
			return e.Service
		case "host":
			return e.Hostname
		case "level":
			return e.Level
		case "component":
			return e.Component
		case "message":
			return e.Message
		case "account":
			return e.Account
		}
		return ""
	}
	if !slices.Contains(LogSummaryFields, by) {
		return nil, errUnknownSummaryField
	}
	counts := map[string]int{}
	_, err := ls.walk(query, func(e *logEntryHead, _ []byte) (bool, error) {
		counts[key(e)]++
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]LogBucket, 0, len(counts))
	for k, n := range counts {
		out = append(out, LogBucket{Key: k, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out, nil
}

// Prune deletes the oldest entries once the store is over either bound,
// until it is at or under 90% of both.
func (ls *LogStore) Prune() error {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	maxEntries, maxBytes := ls.maxEntries.Load(), ls.maxBytes.Load()
	n, b := ls.entries.Load(), ls.bytes.Load()
	if n <= maxEntries && b <= maxBytes {
		return nil
	}
	keepEntries := maxEntries * 9 / 10
	keepBytes := maxBytes / 10 * 9

	// Since ULIDs sort ascending by time, the first keys are the oldest.
	var keys [][]byte
	var dn, db int64
	err := ls.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		prefix := []byte(logKeyPrefix)
		for it.Seek(prefix); it.ValidForPrefix(prefix) && (n-dn > keepEntries || b-db > keepBytes); it.Next() {
			keys = append(keys, it.Item().KeyCopy(nil))
			dn++
			db += it.Item().EstimatedSize()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	if err := ls.Store.DeleteKeys(keys); err != nil {
		return err
	}
	if ls.entries.Add(-dn) < 0 {
		ls.entries.Store(0)
	}
	if ls.bytes.Add(-db) < 0 {
		ls.bytes.Store(0)
	}
	ls.log.InfoE().Int64("pruned", dn).Int64("prunedBytes", db).Int64("entries", n-dn).Int64("bytes", b-db).
		Int64("maxEntries", maxEntries).Int64("maxBytes", maxBytes).Msg("log store pruning")
	return nil
}

// MaxBytes returns the bound on the bytes of the entries.
func (ls *LogStore) MaxBytes() int64 {
	return ls.maxBytes.Load()
}

// MaxEntries returns the current max entries limit.
func (ls *LogStore) MaxEntries() int {
	return int(ls.maxEntries.Load())
}

// SetMaxEntries updates the max entries limit and prunes if the new limit is lower.
func (ls *LogStore) SetMaxEntries(maxEntries int) {
	oldMax := ls.maxEntries.Swap(int64(maxEntries))
	if int64(maxEntries) < oldMax {
		if err := ls.Prune(); err != nil {
			ls.log.ErrorE().Err(err).Msg("log store prune after SetMaxEntries error")
		}
	}
}

// StartGC starts periodic garbage collection on the log store.
func (ls *LogStore) StartGC(stop <-chan struct{}) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = ls.Store.GarbageCollection()
			case <-stop:
				return
			}
		}
	}()
}

const (
	// maxCollectedLogBytes is the largest message the log collector reads.
	maxCollectedLogBytes = 1 << 20
	// maxCollectedLogValues and maxCollectedLogDepth bound an entry's
	// fields: the values at every depth, and how deep they nest. An entry
	// over either is dropped, not cut.
	maxCollectedLogValues = 1024
	maxCollectedLogDepth  = 16
	// logMessageCut and logFieldCut are what a cut entry keeps of its
	// message and of each of its strings.
	logMessageCut = 4096
	logFieldCut   = 1024
)

// Collect stores one message the log collector received in an account,
// as the hub decides it, never as the publisher claims it:
//
//  1. the subject is sys.log.{service}.{publicKey}, and its service is
//     the entry's (that the key is the publisher's is checked before, in
//     collectMsg);
//  2. the message is at most 1 MiB and decodes as a logentry.LogEntry;
//  3. per sender at most 100 entries a second (a burst of 300), per
//     account 1,000;
//  4. id is a new ULID of the store's clock, which is also the key;
//     timestamp the arrival; account the arrival account and sender the
//     subject's key; the publisher's own are discarded;
//  5. control characters in the strings become U+FFFD, and an entry over
//     logentry.MaxEntryBytes is cut to it and marked truncated.
//
// What it drops it counts for the drop report and answers as an error.
func (ls *LogStore) Collect(accountID, subject string, data []byte) error {
	service, sender, ok := parseCollectSubject(subject, logentry.NATSSubjectPrefix)
	if !ok {
		return ls.gate.drop(accountID, "", collectKindLog, dropSubject)
	}
	if len(data) > maxCollectedLogBytes {
		return ls.gate.drop(accountID, sender, collectKindLog, dropSize)
	}
	// The rate before the decode: the subject names the sender, and a
	// message over its sender's rate costs nothing more.
	now := ls.now()
	if !ls.gate.allow(accountID, sender, now) {
		return ls.gate.drop(accountID, sender, collectKindLog, dropRate)
	}
	var entry logentry.LogEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return ls.gate.drop(accountID, sender, collectKindLog, dropDecode)
	}
	if entry.Service != service {
		return ls.gate.drop(accountID, sender, collectKindLog, dropSubject)
	}
	if budget := maxCollectedLogValues; !valuesWithin(entry.Fields, &budget, maxCollectedLogDepth) {
		return ls.gate.drop(accountID, sender, collectKindLog, dropSize)
	}
	entry.ID = ls.newID(now)
	entry.Timestamp = now.UnixMilli()
	entry.Account = accountID
	entry.Sender = sender
	entry.Truncated = false
	boundLogEntry(&entry)
	return ls.PutLogEntry(&entry)
}

// newID is a ULID of now, after every id this store made before in the
// same millisecond.
func (ls *LogStore) newID(now time.Time) string {
	ls.idMu.Lock()
	defer ls.idMu.Unlock()
	id, err := ulid.New(ulid.Timestamp(now), ls.entropy)
	if err != nil { // the millisecond's entropy ran out: a fresh one
		ls.entropy = ulid.Monotonic(rand.Reader, 0)
		id = ulid.MustNew(ulid.Timestamp(now), ls.entropy)
	}
	return id.String()
}

// boundLogEntry replaces control characters in the entry's strings and
// cuts an entry whose JSON is over logentry.MaxEntryBytes: the message to
// logMessageCut bytes of JSON and every other string to logFieldCut, at
// UTF-8 boundaries, then drops the largest fields until it fits. The cuts
// are measured as JSON writes the strings, where '<', '>' and '&' take six
// bytes each, so that what is left fits.
func boundLogEntry(e *logentry.LogEntry) {
	e.Message = cleanControl(e.Message)
	e.Service = cleanControl(e.Service)
	e.Level = cleanControl(e.Level)
	e.Component = cleanControl(e.Component)
	e.Hostname = cleanControl(e.Hostname)
	if len(e.Fields) > 0 {
		e.Fields = cleanValue(e.Fields).(map[string]interface{})
	}
	size := logEntrySize(e)
	if size <= logentry.MaxEntryBytes {
		return
	}
	e.Truncated = true
	e.Message = cutJSON(e.Message, logMessageCut)
	e.Service = cutJSON(e.Service, logFieldCut)
	e.Level = cutJSON(e.Level, logFieldCut)
	e.Component = cutJSON(e.Component, logFieldCut)
	e.Hostname = cutJSON(e.Hostname, logFieldCut)
	for k, v := range e.Fields {
		if s, ok := v.(string); ok {
			e.Fields[k] = cutJSON(s, logFieldCut)
		}
	}
	for size = logEntrySize(e); size > logentry.MaxEntryBytes && len(e.Fields) > 0; size = logEntrySize(e) {
		type fieldSize struct {
			key  string
			size int
		}
		sizes := make([]fieldSize, 0, len(e.Fields))
		for k, v := range e.Fields {
			kb, _ := json.Marshal(k)
			vb, _ := json.Marshal(v)
			sizes = append(sizes, fieldSize{k, len(kb) + len(vb) + 2}) // the colon and the comma
		}
		sort.Slice(sizes, func(i, j int) bool {
			if sizes[i].size != sizes[j].size {
				return sizes[i].size > sizes[j].size
			}
			return sizes[i].key < sizes[j].key
		})
		over := size - logentry.MaxEntryBytes
		for _, f := range sizes {
			if over <= 0 {
				break
			}
			delete(e.Fields, f.key)
			over -= f.size
		}
	}
	if len(e.Fields) == 0 {
		e.Fields = nil
	}
}

// valuesWithin reports whether v holds at most *budget values (each key of
// an object and each element of an array counts one) nested at most depth
// deep; it spends *budget as it walks and stops once it runs out.
func valuesWithin(v interface{}, budget *int, depth int) bool {
	switch t := v.(type) {
	case map[string]interface{}:
		if depth <= 0 {
			return false
		}
		for _, x := range t {
			if *budget--; *budget < 0 || !valuesWithin(x, budget, depth-1) {
				return false
			}
		}
	case []interface{}:
		if depth <= 0 {
			return false
		}
		for _, x := range t {
			if *budget--; *budget < 0 || !valuesWithin(x, budget, depth-1) {
				return false
			}
		}
	}
	return true
}

func logEntrySize(e *logentry.LogEntry) int {
	b, err := json.Marshal(e)
	if err != nil {
		return 0
	}
	return len(b)
}

// cleanValue replaces control characters in every string of a decoded
// JSON value, keys included.
func cleanValue(v interface{}) interface{} {
	switch t := v.(type) {
	case string:
		return cleanControl(t)
	case map[string]interface{}:
		for k, x := range t {
			c := cleanControl(k)
			if c != k {
				delete(t, k)
			}
			t[c] = cleanValue(x)
		}
		return t
	case []interface{}:
		for i, x := range t {
			t[i] = cleanValue(x)
		}
		return t
	}
	return v
}

// controlChar reports whether c is a C0 control character other than tab
// and newline, or DEL.
func controlChar(c byte) bool {
	return (c < 0x20 && c != '\t' && c != '\n') || c == 0x7f
}

// cleanControl replaces each control character of s with U+FFFD.
func cleanControl(s string) string {
	i := 0
	for i < len(s) && !controlChar(s[i]) {
		i++
	}
	if i == len(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteString(s[:i])
	for ; i < len(s); i++ {
		if controlChar(s[i]) {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// invalidUTF8Enc is how many bytes encoding/json writes for one byte that
// is not UTF-8: "\ufffd" (6) up to Go 1.26, U+FFFD itself (3) from Go 1.27.
var invalidUTF8Enc = func() int {
	b, _ := json.Marshal("\xff")
	return len(b) - 2
}()

// cutJSON cuts s, at a UTF-8 boundary, to the longest start that
// encoding/json writes in at most n bytes, quotes aside. It counts six
// bytes for every character json writes as a \u escape, and a byte that is
// not UTF-8 as the running encoder writes it, so the cut is never over n.
func cutJSON(s string, n int) string {
	size := 0
	for i := 0; i < len(s); {
		c := s[i]
		w, enc := 1, 1
		switch {
		case c == '"' || c == '\\' || c == '\n' || c == '\r' || c == '\t':
			enc = 2
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			enc = 6
		case c >= utf8.RuneSelf:
			r, rw := utf8.DecodeRuneInString(s[i:])
			w, enc = rw, rw
			if r == '\u2028' || r == '\u2029' {
				enc = 6
			} else if r == utf8.RuneError && rw == 1 {
				enc = invalidUTF8Enc
			}
		}
		if size+enc > n {
			return s[:i]
		}
		size += enc
		i += w
	}
	return s
}
