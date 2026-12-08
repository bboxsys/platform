package admin

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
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
	// "" for an instance that reports in process or on a legacy subject.
	Sender          string       `json:"sender,omitempty"`
	StartedAt       time.Time    `json:"started_at"`
	LastSeen        time.Time    `json:"last_seen"`
	Online          bool         `json:"online"`
	IntervalSeconds int          `json:"interval_seconds"`
	Totals          usage.Totals `json:"totals"`
	LastRunAt       time.Time    `json:"last_run_at"`
}

// AIUsageGroup is the totals of the records sharing one grouping key.
type AIUsageGroup struct {
	Key    string       `json:"key"`
	Totals usage.Totals `json:"totals"`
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

	// gate holds the collector's rate buckets and uncounted drops.
	gate *collectGate
	// reserved are the instances that report in process: the collector
	// drops what arrives under their names over NATS.
	reservedMu sync.RWMutex
	reserved   map[string]bool
}

var _ usage.Local = (*AIUsageStore)(nil)

// NewAIUsageStore opens the store at location. A zero retention means
// DefaultAIUsageRetention. Opening deletes the instance rows dated more
// than a minute after the open, by last seen or by heartbeat: the
// instance's next heartbeat writes its row again.
func NewAIUsageStore(location string, retention time.Duration, l *logger.Logger) (*AIUsageStore, error) {
	st, err := store.NewStore(&store.Options{
		Location:    location,
		Application: "blackbox",
		Component:   "ai_usage_store",
	})
	if err != nil {
		return nil, err
	}
	if retention <= 0 {
		retention = DefaultAIUsageRetention
	}
	s := &AIUsageStore{
		Store:     st,
		log:       l,
		retention: retention,
		now:       time.Now,
		gate:      newCollectGate(usageCollectLimits),
		reserved:  map[string]bool{},
	}
	removed, err := s.removeRowsAhead()
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	if l != nil {
		l.InfoE().Int("removed", removed).Msg("ai usage store opened")
	}
	return s, nil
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

// ReserveInstance names an instance that reports in process (usage.Local):
// a record or heartbeat under its name that arrives over NATS is dropped.
// A usage.Recorder with this store as its Local calls it.
func (s *AIUsageStore) ReserveInstance(name string) {
	s.reservedMu.Lock()
	defer s.reservedMu.Unlock()
	s.reserved[name] = true
}

func (s *AIUsageStore) isReserved(name string) bool {
	s.reservedMu.RLock()
	defer s.reservedMu.RUnlock()
	return s.reserved[name]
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
// created or updated.
func (s *AIUsageStore) PutRecord(r usage.Record) error {
	if r.ID == "" || r.Instance == "" {
		return errors.New("ai usage: record needs id and instance")
	}
	if r.At.IsZero() {
		r.At = s.now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := aiUsageRecordPrefix + r.ID
	found, err := s.exists(key)
	if err != nil {
		return err
	}
	if found {
		return nil
	}
	id := aiInstanceID(r.Instance, r.Host)
	row, ok, err := s.getInstance(id)
	if err != nil {
		return err
	}
	// While the row is online and has a sender, a record of another sender
	// is refused, as a heartbeat is: it would name the row's account under
	// another identity's key.
	if ok && row.Sender != "" && r.Sender != row.Sender && online(row.AIInstanceSummary, s.now()) {
		return errAIRecordSender
	}
	if err := s.Store.PutOneWithTTL(key, r, s.retention); err != nil {
		return err
	}
	if !ok {
		row = aiInstanceRow{
			AIInstanceSummary: AIInstanceSummary{ID: id, Instance: r.Instance, Host: r.Host},
			FirstSeen:         r.At,
		}
	}
	if r.Service != "" {
		row.Service = r.Service
	}
	if r.SourceAccount != "" {
		row.SourceAccount = r.SourceAccount
	}
	// The row's sender and account change together: an online row with a
	// sender takes no record of another sender (above).
	row.Sender = r.Sender
	if r.At.After(row.LastRunAt) {
		row.LastRunAt = r.At
	}
	if r.At.After(row.LastSeen) {
		row.LastSeen = r.At
	}
	if row.HasHeartbeat && r.At.After(row.HeartbeatAt) {
		row.Totals.Add(r)
	}
	return s.Store.PutOne(aiUsageInstancePrefix+id, row)
}

// errAIHeartbeatSender is PutHeartbeat's answer to a heartbeat from
// another sender than the online row's, and errAIRecordSender PutRecord's
// to such a record.
var (
	errAIHeartbeatSender = errors.New("ai usage: heartbeat from another sender than the instance's")
	errAIRecordSender    = errors.New("ai usage: record from another sender than the instance's")
)

// PutHeartbeat creates or updates the instance the heartbeat describes.
// LastSeen only moves forward (a late heartbeat never hides a newer run).
// While the row is online and has a sender, a heartbeat of another sender
// is refused with errAIHeartbeatSender.
func (s *AIUsageStore) PutHeartbeat(h usage.Heartbeat) error {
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
	if row.Sender != "" && h.Sender != row.Sender && online(row.AIInstanceSummary, s.now()) {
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
	if h.SourceAccount != "" {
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

func (s *AIUsageStore) records() ([]usage.Record, error) {
	var recs []usage.Record
	if err := s.Store.Get(aiUsageRecordPrefix, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// Instances returns every known instance sorted by instance then host.
// An instance is online when its last sign of life is within
// usage.OfflineAfter heartbeat intervals. An instance that has not sent a
// heartbeat yet has its totals computed from the records stored here.
func (s *AIUsageStore) Instances() ([]AIInstanceSummary, error) {
	rows, err := s.instanceRows()
	if err != nil {
		return nil, err
	}
	var fromRecords map[string]*usage.Totals
	for _, row := range rows {
		if !row.HasHeartbeat {
			fromRecords = map[string]*usage.Totals{}
			break
		}
	}
	if fromRecords != nil {
		recs, err := s.records()
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			id := aiInstanceID(r.Instance, r.Host)
			t := fromRecords[id]
			if t == nil {
				t = &usage.Totals{}
				fromRecords[id] = t
			}
			t.Add(r)
		}
	}
	now := s.now()
	out := make([]AIInstanceSummary, 0, len(rows))
	for _, row := range rows {
		sum := row.AIInstanceSummary
		sum.Online = online(sum, now)
		if !row.HasHeartbeat {
			sum.Totals = usage.Totals{}
			if t := fromRecords[sum.ID]; t != nil {
				sum.Totals = *t
			}
		}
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

// Runs returns the records matching q, newest first, and how many match
// in all. Limit defaults to 100 and is capped at 500.
func (s *AIUsageStore) Runs(q AIRunQuery) ([]usage.Record, int, error) {
	recs, err := s.records()
	if err != nil {
		return nil, 0, err
	}
	// Record IDs are ULIDs, so key order is time order; walk it backwards.
	matched := make([]usage.Record, 0)
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		if q.Instance != "" && r.Instance != q.Instance {
			continue
		}
		if q.Host != "" && r.Host != q.Host {
			continue
		}
		if q.AccountID != "" && r.AccountID != q.AccountID {
			continue
		}
		if q.Model != "" && r.Model != q.Model {
			continue
		}
		matched = append(matched, r)
	}
	total := len(matched)
	limit := q.Limit
	if limit <= 0 {
		limit = aiUsageDefaultRunsLimit
	}
	if limit > aiUsageMaxRunsLimit {
		limit = aiUsageMaxRunsLimit
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []usage.Record{}, total, nil
	}
	matched = matched[offset:]
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return matched, total, nil
}

// Summary totals the records at or after since by group: instance
// ({instance}@{host}), model, account (the account a record arrived from
// over NATS, else the run's account), day (UTC date, YYYY-MM-DD), identity (the run's
// user_id) or alias (the model gateway alias). Days sort ascending; the
// other groups by runs, most first. The totals carry the cost of the runs
// that reported one (usage.cost_micros).
func (s *AIUsageStore) Summary(since time.Time, group string) ([]AIUsageGroup, error) {
	keyOf, err := aiUsageGroupKey(group)
	if err != nil {
		return nil, err
	}
	recs, err := s.records()
	if err != nil {
		return nil, err
	}
	groups := map[string]*usage.Totals{}
	for _, r := range recs {
		if r.At.Before(since) {
			continue
		}
		k := keyOf(r)
		t := groups[k]
		if t == nil {
			t = &usage.Totals{}
			groups[k] = t
		}
		t.Add(r)
	}
	out := make([]AIUsageGroup, 0, len(groups))
	for k, t := range groups {
		out = append(out, AIUsageGroup{Key: k, Totals: *t})
	}
	sort.Slice(out, func(i, j int) bool {
		if group != AIUsageGroupDay && out[i].Totals.Runs != out[j].Totals.Runs {
			return out[i].Totals.Runs > out[j].Totals.Runs
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// AISessionSpend is what one client session spent through the model
// gateway: the records of one identity that carry one session id (Claude
// Code's x-claude-code-session-id).
type AISessionSpend struct {
	SessionID string `json:"session_id"`
	// Identity is the caller (RunRecord.UserID). A session id is the
	// client's, so sessions are kept apart by identity as well.
	Identity string `json:"identity"`
	// AccountID is the caller's account.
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
	// Since drops records before it.
	Since    time.Time
	Identity string
	// Limit caps the answer: at most aiUsageMaxSessions, which is also
	// the default.
	Limit int
}

// Sessions totals the model gateway's records that carry a session id by
// identity and session, newest last call first, at most q.Limit of them.
// Records of other instances and gateway calls without a session id are
// not counted.
func (s *AIUsageStore) Sessions(q AISessionQuery) ([]AISessionSpend, error) {
	recs, err := s.records()
	if err != nil {
		return nil, err
	}
	type key struct{ identity, session string }
	type acc struct {
		AISessionSpend
		aliases map[string]bool
		agents  map[string]bool
	}
	sessions := map[key]*acc{}
	for _, r := range recs {
		if r.Instance != gateway.UsageInstance || r.SessionID == "" || r.At.Before(q.Since) {
			continue
		}
		if q.Identity != "" && r.UserID != q.Identity {
			continue
		}
		k := key{r.UserID, r.SessionID}
		a := sessions[k]
		if a == nil {
			a = &acc{
				AISessionSpend: AISessionSpend{SessionID: r.SessionID, Identity: r.UserID, AccountID: r.AccountID, FirstSeen: r.At, LastSeen: r.At},
				aliases:        map[string]bool{},
				agents:         map[string]bool{},
			}
			sessions[k] = a
		}
		a.Calls++
		if r.Error != "" {
			a.Errors++
		}
		a.Usage.Add(r.Usage)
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

// errAIUsageGroup reports an unknown summary grouping.
var errAIUsageGroup = errors.New("group must be instance, model, account, day, identity, or alias")

func aiUsageGroupKey(group string) (func(usage.Record) string, error) {
	switch group {
	case AIUsageGroupInstance:
		return func(r usage.Record) string { return aiInstanceID(r.Instance, r.Host) }, nil
	case AIUsageGroupModel:
		return func(r usage.Record) string { return r.Model }, nil
	case AIUsageGroupAccount:
		// A record that arrived over NATS counts under the account it came
		// from, whatever account it names.
		return func(r usage.Record) string {
			if r.SourceAccount != "" {
				return r.SourceAccount
			}
			return r.AccountID
		}, nil
	case AIUsageGroupDay:
		return func(r usage.Record) string { return r.At.UTC().Format("2006-01-02") }, nil
	case AIUsageGroupIdentity:
		// The identity a record that arrived over NATS names is its
		// publisher's word: it is counted apart, under the account and
		// the key it came from ({source_account}/{sender}/{user_id}).
		return func(r usage.Record) string {
			if r.Sender != "" {
				return r.SourceAccount + "/" + r.Sender + "/" + r.UserID
			}
			return r.UserID
		}, nil
	case AIUsageGroupAlias:
		return func(r usage.Record) string { return r.Alias }, nil
	}
	return nil, errAIUsageGroup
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
// arrived in the given account, as the hub decides it:
//
//   - the subject is sys.ai.{usage|heartbeat}.{instance}.{publicKey} or,
//     while legacy subjects are accepted, without the key (sender ""),
//     and its instance is the message's;
//   - the message is at most 8,192 bytes and decodes;
//   - per sender at most 50 messages a second (a burst of 1,000), per
//     account 500;
//   - an instance reserved by an in-process Recorder is not taken;
//   - a record's id is a ULID, and neither it nor its time is more than a
//     minute ahead of the arrival, nor its time older than the retention;
//     a heartbeat is not dated more than a minute ahead;
//   - source_account is the arrival account and sender the subject's key.
//
// What it drops it counts for the drop report and answers as an error.
func (s *AIUsageStore) handleAIUsageMessage(accountID, subject string, data []byte) error {
	kind := collectKindUsage
	instance, sender, ok := parseCollectSubject(subject, usage.SubjectPrefix+".usage")
	if !ok {
		kind = collectKindHeartbeat
		instance, sender, ok = parseCollectSubject(subject, usage.SubjectPrefix+".heartbeat")
	}
	if !ok {
		if !strings.HasPrefix(subject, usage.SubjectPrefix+".heartbeat.") {
			kind = collectKindUsage
		}
		return s.gate.drop(accountID, "", kind, dropSubject)
	}
	if len(data) > maxCollectedUsageBytes {
		return s.gate.drop(accountID, sender, kind, dropSize)
	}
	// The rate before the decode, as the log collector does.
	bucket := sender
	if bucket == "" {
		bucket = legacySender(instance)
	}
	now := s.now()
	if !s.gate.allow(accountID, bucket, now) {
		return s.gate.drop(accountID, sender, kind, dropRate)
	}
	var r usage.Record
	var h usage.Heartbeat
	var err error
	if kind == collectKindUsage {
		err = json.Unmarshal(data, &r)
	} else {
		err = json.Unmarshal(data, &h)
	}
	if err != nil {
		return s.gate.drop(accountID, sender, kind, dropDecode)
	}
	if (kind == collectKindUsage && r.Instance != instance) || (kind == collectKindHeartbeat && h.Instance != instance) {
		return s.gate.drop(accountID, sender, kind, dropSubject)
	}
	if s.isReserved(instance) {
		return s.gate.drop(accountID, sender, kind, dropReserved)
	}
	ahead := now.Add(collectAhead)
	if kind == collectKindHeartbeat {
		if h.At.After(ahead) {
			return s.gate.drop(accountID, sender, kind, dropAhead)
		}
		h.SourceAccount = accountID
		h.Sender = sender
		if err := s.PutHeartbeat(h); err != nil {
			if errors.Is(err, errAIHeartbeatSender) {
				return s.gate.drop(accountID, sender, kind, dropSender)
			}
			return err
		}
		return nil
	}
	id, err := ulid.ParseStrict(r.ID)
	if err != nil || id.String() != r.ID {
		return s.gate.drop(accountID, sender, kind, dropDecode)
	}
	if ulid.Time(id.Time()).After(ahead) || r.At.After(ahead) {
		return s.gate.drop(accountID, sender, kind, dropAhead)
	}
	if r.At.Before(now.Add(-s.retention)) {
		return s.gate.drop(accountID, sender, kind, dropOld)
	}
	r.SourceAccount = accountID
	r.Sender = sender
	if err := s.PutRecord(r); err != nil {
		if errors.Is(err, errAIRecordSender) {
			return s.gate.drop(accountID, sender, kind, dropSender)
		}
		return err
	}
	return nil
}
