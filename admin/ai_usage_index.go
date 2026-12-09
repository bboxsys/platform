package admin

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/dgraph-io/badger/v4"
)

// The store keeps two indexes of its records in memory, so that the reads
// the console makes on every open do not decode every record: the run
// counts (ai_usage_count.go), and the totals of the summary per UTC hour
// of the records' time and per combination of the summary's fields. One
// walk at the open fills both, off the lock, while PutRecord adds to them;
// until it ends, a read that would walk every record waits for it, at most
// fillWait, rather than read as much again beside it.
//
// What they hold grows with the distinct values the records carry, which
// a publisher chooses, so it is bounded: every write drops what has
// expired; a sender's new combinations take at most a share of
// usageIndexMaxBytes, as estimated (the host's own records, of no sender,
// take none), and all of them together at most the whole. A record whose combination would pass either bound is counted
// under the combination usageOverflow, whose every value is that string:
// the totals still add up, and the index is never dropped. A count with a
// filter walks the records while one counted so is held.

// usageIndexMaxBytes is the most memory the indexes may hold. A million
// records of a gateway with 8 aliases and 5 identities over 30 days take
// about a third of it.
const usageIndexMaxBytes = 64 << 20

// usageSenderShares is how many senders' worth of new combinations the
// indexes hold: one sender's take at most 1/usageSenderShares of the
// limit.
const usageSenderShares = 8

// usageOverflow is every value of the combination that counts the records
// over the index's bounds.
const usageOverflow = "(other)"

// What one combination of an hour, one string and one hour cost in
// memory, as size estimates it: the combination's key, its totals, and
// the maps' entries.
const (
	usageAggCost    = 320
	usageInternCost = 64
	usageHourCost   = 64
)

// usageCombo is a record's value of every summary field but day, which
// comes from the hour.
type usageCombo struct {
	instance, model, account, identity, alias, operation, provider, sender string
}

// hourOverflow is the summary's combination of the records over a bound.
var hourOverflow = usageCombo{usageOverflow, usageOverflow, usageOverflow, usageOverflow,
	usageOverflow, usageOverflow, usageOverflow, usageOverflow}

func (c usageCombo) bytes() int64 {
	return int64(len(c.instance) + len(c.model) + len(c.account) + len(c.identity) +
		len(c.alias) + len(c.operation) + len(c.provider) + len(c.sender))
}

func comboOf(r usage.Record) usageCombo {
	return usageCombo{
		instance:  aiUsageGroupValue[AIUsageGroupInstance](r),
		model:     r.Model,
		account:   aiUsageGroupValue[AIUsageGroupAccount](r),
		identity:  aiUsageGroupValue[AIUsageGroupIdentity](r),
		alias:     r.Alias,
		operation: r.Operation,
		provider:  r.Provider,
		sender:    r.Sender,
	}
}

// field is c's value of a summary field; day is the hour's date.
func (c usageCombo) field(f string, hour int64) string {
	switch f {
	case AIUsageGroupInstance:
		return c.instance
	case AIUsageGroupModel:
		return c.model
	case AIUsageGroupAccount:
		return c.account
	case AIUsageGroupDay:
		return time.Unix(hour*3600, 0).UTC().Format("2006-01-02")
	case AIUsageGroupIdentity:
		return c.identity
	case AIUsageGroupAlias:
		return c.alias
	case AIUsageGroupOperation:
		return c.operation
	case AIUsageGroupProvider:
		return c.provider
	case AIUsageGroupSender:
		return c.sender
	}
	return ""
}

// usageAgg is the totals of the records of one hour and combination.
type usageAgg struct {
	totals      usage.Totals
	first, last time.Time
}

// usageHours is the summary's index: per hour (Unix seconds / 3600 of a
// record's time), per combination. Its methods need AIUsageStore.mu.
type usageHours struct {
	hours map[int64]map[usageCombo]*usageAgg
	// intern keeps one copy of each string the combinations hold.
	intern map[string]string
	// prunedBefore is the first hour kept: prune dropped the ones before,
	// and add and merge take none of them again.
	prunedBefore int64
	// aggs counts the combinations of every hour, strBytes the bytes of
	// the strings intern holds. They size the index (size).
	aggs, strBytes int64
	// senderBytes is what each sender's combinations cost, as size
	// estimates it, their strings counted whole.
	senderBytes map[string]int64
}

func newUsageHours() *usageHours {
	return &usageHours{hours: map[int64]map[usageCombo]*usageAgg{}, intern: map[string]string{},
		prunedBefore: math.MinInt64, senderBytes: map[string]int64{}}
}

func (h *usageHours) str(s string) string {
	if v, ok := h.intern[s]; ok {
		return v
	}
	h.intern[s] = s
	h.strBytes += int64(len(s))
	return s
}

// size estimates the memory the index holds, in bytes.
func (h *usageHours) size() int64 {
	return h.aggs*usageAggCost + int64(len(h.intern))*usageInternCost + h.strBytes + int64(len(h.hours))*usageHourCost
}

func hourOf(t time.Time) int64 {
	u := t.Unix()
	if u < 0 && u%3600 != 0 {
		return u/3600 - 1
	}
	return u / 3600
}

// add counts r, unless its hour was pruned. A combination the hour does
// not hold yet is counted under hourOverflow instead when full is set or
// the sender's combinations already cost share bytes (share 0: no share).
func (h *usageHours) add(r usage.Record, full bool, share int64) {
	hr := hourOf(r.At)
	if hr < h.prunedBefore {
		return
	}
	c := comboOf(r)
	m := h.hours[hr]
	if m == nil {
		m = map[usageCombo]*usageAgg{}
		h.hours[hr] = m
	}
	a := m[c]
	if a == nil && c != hourOverflow {
		cost := usageAggCost + c.bytes()
		if full || (share > 0 && h.senderBytes[c.sender]+cost > share) {
			c = hourOverflow
			a = m[c]
		}
	}
	if a == nil {
		h.senderBytes[c.sender] += usageAggCost + c.bytes()
		c = usageCombo{h.str(c.instance), h.str(c.model), h.str(c.account), h.str(c.identity),
			h.str(c.alias), h.str(c.operation), h.str(c.provider), h.str(c.sender)}
		a = &usageAgg{first: r.At, last: r.At}
		m[c] = a
		h.aggs++
	}
	a.totals.Add(r)
	if r.At.Before(a.first) {
		a.first = r.At
	}
	if r.At.After(a.last) {
		a.last = r.At
	}
}

// merge adds o to h, but for the hours h pruned.
func (h *usageHours) merge(o *usageHours) {
	for hr, m := range o.hours {
		if hr < h.prunedBefore {
			continue
		}
		for c, a := range m {
			c = usageCombo{h.str(c.instance), h.str(c.model), h.str(c.account), h.str(c.identity),
				h.str(c.alias), h.str(c.operation), h.str(c.provider), h.str(c.sender)}
			hm := h.hours[hr]
			if hm == nil {
				hm = map[usageCombo]*usageAgg{}
				h.hours[hr] = hm
			}
			if b := hm[c]; b != nil {
				mergeTotals(&b.totals, a.totals)
				if a.first.Before(b.first) {
					b.first = a.first
				}
				if a.last.After(b.last) {
					b.last = a.last
				}
			} else {
				cp := *a
				hm[c] = &cp
				h.aggs++
				h.senderBytes[c.sender] += usageAggCost + c.bytes()
			}
		}
	}
}

// mergeTotals adds o to t.
func mergeTotals(t *usage.Totals, o usage.Totals) {
	t.Runs += o.Runs
	t.Turns += o.Turns
	t.ToolCalls += o.ToolCalls
	t.Errors += o.Errors
	t.Usage.Add(o.Usage)
}

// prune drops the hours before the given one; the reads walk the records
// there. The strings only those hours held go with them. It looks at the
// hours once for each new bound, so a write may call it.
func (h *usageHours) prune(before int64) {
	if before <= h.prunedBefore {
		return
	}
	h.prunedBefore = before
	dropped := false
	for hr := range h.hours {
		if hr < before {
			delete(h.hours, hr)
			dropped = true
		}
	}
	if !dropped {
		return
	}
	h.intern = map[string]string{}
	h.senderBytes = map[string]int64{}
	h.aggs, h.strBytes = 0, 0
	for _, m := range h.hours {
		h.aggs += int64(len(m))
		for c := range m {
			h.senderBytes[c.sender] += usageAggCost + c.bytes()
			for _, v := range []string{c.instance, c.model, c.account, c.identity, c.alias, c.operation, c.provider, c.sender} {
				if _, ok := h.intern[v]; !ok {
					h.intern[v] = v
					h.strBytes += int64(len(v))
				}
			}
		}
	}
}

// usageIndex is the two indexes and the state of their fill, under
// AIUsageStore.mu.
type usageIndex struct {
	counts *runCounts
	hours  *usageHours
	// filling is set from the start of the fill's transaction: PutRecord
	// adds to the indexes from then on. ready is set once the fill has
	// added what it found.
	filling, ready bool
	// overflowLogged is when the last line about a record counted under
	// usageOverflow was written.
	overflowLogged time.Time
}

func newUsageIndex() usageIndex {
	return usageIndex{counts: newRunCounts(), hours: newUsageHours()}
}

// indexStored adds a record PutRecord just stored, with the expiry its TTL
// gave it, once it has dropped what has expired; the caller holds s.mu.
func (s *AIUsageStore) indexStored(r usage.Record, expiresAt int64) {
	if !s.index.filling && !s.index.ready {
		return
	}
	s.dropExpired(s.now())
	addBounded(s.index.counts, s.index.hours, r, expiryMinute(uint64(max(expiresAt, 1))), s.indexLimit)
	s.noteOverflow()
}

// addBounded adds r to counts and hours, within limit: the two together,
// and a sender's combinations in each a share of it. A record of no sender
// is the host's own, from a Recorder in its process, and takes no share.
func addBounded(counts *runCounts, hours *usageHours, r usage.Record, minute, limit int64) {
	full := counts.size()+hours.size() >= limit
	share := int64(0)
	if r.Sender != "" {
		share = limit / usageSenderShares
	}
	counts.add(runCombo{r.Instance, r.Host, r.AccountID, r.Model}, r.Sender, minute, 1, full, share)
	hours.add(r, full, share)
}

// noteOverflow writes, at most once an hour, that records are counted
// under usageOverflow; the caller holds s.mu.
func (s *AIUsageStore) noteOverflow() {
	if s.log == nil || !s.index.counts.overflowing() || s.now().Sub(s.index.overflowLogged) < time.Hour {
		return
	}
	s.index.overflowLogged = s.now()
	s.log.WarnE().Int64("limit_bytes", s.indexLimit).Msg("ai usage store: records over the index's bounds are counted under " + usageOverflow)
}

// dropExpired drops from the indexes the counts of the records expired at
// now and the hours the summary no longer reads from them; the caller
// holds s.mu.
func (s *AIUsageStore) dropExpired(now time.Time) {
	s.index.counts.expire(now.Unix())
	s.index.hours.prune(s.exactFrom(now) - 1)
}

// fillIndex fills the indexes with one walk of the stored records, without
// holding s.mu over it: under s.mu it opens the read transaction and marks
// the fill, so that every record PutRecord stores from then on is added
// to the indexes and the walk sees exactly the records stored before. It
// then adds what it found and marks the indexes ready.
func (s *AIUsageStore) fillIndex(ctx context.Context) {
	s.mu.Lock()
	txn := s.Store.DB.NewTransaction(false)
	s.index.filling = true
	s.mu.Unlock()
	defer txn.Discard()

	counts, hours := newRunCounts(), newUsageHours()
	opts := badger.DefaultIteratorOptions
	opts.Prefix = []byte(aiUsageRecordPrefix)
	opts.PrefetchValues = false
	it := txn.NewIterator(opts)
	var err error
	n := 0
	for it.Rewind(); it.Valid(); it.Next() {
		if err = ctx.Err(); err != nil {
			break
		}
		item := it.Item()
		var r usage.Record
		if item.Value(func(v []byte) error { return json.Unmarshal(v, &r) }) != nil {
			continue
		}
		addBounded(counts, hours, r, expiryMinute(item.ExpiresAt()), s.indexLimit)
		n++
	}
	it.Close()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.index = newUsageIndex()
		return
	}
	// What has expired goes at the next write or read. What PutRecord
	// added during the fill was bounded on its own; the two together may
	// pass the limit by that much.
	s.index.counts.merge(counts)
	s.index.hours.merge(hours)
	s.index.ready = true
	s.noteOverflow()
	if s.log != nil {
		s.log.InfoE().Int("records", n).Msg("ai usage store: index filled")
	}
}

// countedRuns answers q from the counts, and false while they are not
// ready.
func (s *AIUsageStore) countedRuns(q AIRunQuery) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.index.ready {
		return 0, false
	}
	s.dropExpired(s.now())
	if (q.Instance != "" || q.Host != "" || q.AccountID != "" || q.Model != "") && s.index.counts.overflowing() {
		// The records counted under usageOverflow match no filter.
		return 0, false
	}
	return s.index.counts.count(q), true
}

// exactFrom is the first hour whose records the index holds exactly at
// now: every record of a later hour is still held, since a record is
// stored at most collectAhead before its time and kept the retention from
// then. The records of earlier hours may have expired one by one.
func (s *AIUsageStore) exactFrom(now time.Time) int64 {
	return hourOf(now.Add(-s.retention).Add(collectAhead+time.Second)) + 1
}

// indexedSummary adds to groups the index's totals of the hours from the
// given one on; false while the index is not ready.
func (s *AIUsageStore) indexedSummary(fromHour int64, fields []string, groups map[string]*AIUsageGroup) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.index.ready {
		return false
	}
	s.dropExpired(s.now())
	values := make([]string, len(fields))
	for hr, m := range s.index.hours.hours {
		if hr < fromHour {
			continue
		}
		for c, a := range m {
			for i, f := range fields {
				values[i] = c.field(f, hr)
			}
			addGroup(groups, fields, values, a.totals, a.first, a.last)
		}
	}
	return true
}
