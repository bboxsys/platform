package admin

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai/usage"
)

// The store keeps two indexes of its records in memory, so that the reads
// the console makes on every open do not decode every record: the run
// counts (ai_usage_count.go), and the totals of the summary per UTC hour
// of the records' time and per combination of the summary's fields. Each
// record's transaction writes them to disk as well (ai_usage_persist.go);
// the open reads that back, off the lock, while PutRecord adds to them.
// Until the fill ends (seconds at the first open of a store written
// before v0.41.0, which counts every record once), a read that would walk
// every record waits for it, at most fillWait, rather than read as much
// again beside it.
//
// What they hold grows with the distinct values the records carry, which
// a publisher chooses, so it is bounded: every write drops what has
// expired; a sender's new combinations take at most a share of
// usageIndexMaxBytes, as estimated (the host's own records, of no sender,
// and those of the installation's gateway take none), and all of them
// together at most the whole. A sender's share shrinks as the indexes fill
// (senderShare) and is nothing once they hold seven eighths of the limit:
// however many senders there are, their combinations leave an eighth to the
// records that take no share. The run counts' minutes (runCounts.ledger) are
// in the size and in no share, and may still take of it. A record whose
// combination would pass either bound is counted under the combination
// usageOverflow, whose every value is that string: the totals still add up,
// and the index is never dropped. A count with a filter walks the records
// while one counted so is held.
//
// The account and the user a gateway call was made for are the key
// holder's word, and the gateway writes them into records of no sender
// beside the admin server, and into those of one sender, its own key, from a
// process apart (collectFrom's vouched). So one identity's combinations that
// name either take at most a share as well (payer), and past it only those
// two values are counted as usageOverflow: what a key holder claims never
// moves another field, nor what another caller of the gateway has. That
// share shrinks as the indexes fill (claimShare) and is nothing once they
// hold three quarters of the limit: however many callers name whom they
// call for, a quarter is left to the combinations that name nobody, and the
// senders may take half of that.

// usageIndexMaxBytes is the most memory the indexes may hold. A million
// records of a gateway with 8 aliases and 5 identities over 30 days take
// about a third of it. The estimate is within about 6 % of the heap, and
// the limit is about 150,000 combinations of a gateway's calls, at 410 to
// 550 bytes each (BenchmarkUsageIndexAtItsBound).
const usageIndexMaxBytes = 64 << 20

// usageSenderShares is what a share is counted in: one sender's combinations
// take at most 1/usageSenderShares of the limit in each of the two indexes.
const usageSenderShares = 8

// senderShare is the most one sender's combinations may take in each of the
// two indexes while they hold held bytes of limit together: an eighth while
// they are at most five eighths full, then half of what is left below seven
// eighths of the limit.
func senderShare(limit, held int64) int64 {
	return shareBelow(limit, held, limit-limit/8)
}

// claimShare is the most one identity's combinations that name whom its
// calls were made for may take while the indexes hold held bytes of limit:
// an eighth while they are at most half full, then half of what is left below
// three quarters of the limit.
func claimShare(limit, held int64) int64 {
	return shareBelow(limit, held, limit-limit/4)
}

// shareBelow is one of the shares that together stay below top: at most
// 1/usageSenderShares of the limit, and half of what is left below top.
func shareBelow(limit, held, top int64) int64 {
	return max(0, min(limit/usageSenderShares, (top-held)/2))
}

// usageOverflow is every value of the combination that counts the records
// over the index's bounds.
const usageOverflow = "(other)"

// What one combination of an hour, one string and one hour cost in
// memory, as size estimates it: the combination's key, its totals, and
// the maps' entries.
const (
	usageAggCost    = 352
	usageInternCost = 64
	usageHourCost   = 64
)

// usageCombo is a record's value of every summary field but day, which
// comes from the hour.
type usageCombo struct {
	instance, model, account, identity, alias, operation, provider, sender string
	onBehalfAccount, onBehalfUser                                          string
}

// hourOverflow is the summary's combination of the records over a bound.
var hourOverflow = usageCombo{usageOverflow, usageOverflow, usageOverflow, usageOverflow,
	usageOverflow, usageOverflow, usageOverflow, usageOverflow, usageOverflow, usageOverflow}

func (c usageCombo) bytes() int64 {
	var n int64
	for _, v := range c.fields() {
		n += int64(len(v))
	}
	return n
}

// trusted reports whether the records of c are the host's own, of no
// sender, or its gateway's: those have a sender, and count under the caller
// they name. Any other sender's count under it (aiUsageGroupValue's
// identity), whatever they name.
func (c usageCombo) trusted() bool {
	return c.sender == "" || !strings.HasPrefix(c.identity, c.account+"/"+c.sender+"/")
}

// claims reports whether the records of c are trusted but for whom their
// calls were made for, which is their caller's word.
func (c usageCombo) claims() bool {
	named := c.onBehalfAccount != "" || c.onBehalfUser != ""
	folded := c.onBehalfAccount == usageOverflow && c.onBehalfUser == usageOverflow
	return named && !folded && c.trusted()
}

// payer is whose share of the index the combination c takes: its
// sender's; of a trusted one, the identity's that named whom the call was
// made for; "" for the host's own values and its gateway's, which no share
// bounds.
func (c usageCombo) payer() string {
	switch {
	case c.claims():
		return "on behalf:" + c.identity
	case c.trusted():
		return ""
	}
	return c.sender
}

// overBound is the combination that counts the records of c when c would
// pass a bound: c without its claims when they are what is bounded, else
// hourOverflow.
func (c usageCombo) overBound() usageCombo {
	if c.claims() {
		c.onBehalfAccount, c.onBehalfUser = usageOverflow, usageOverflow
		return c
	}
	return hourOverflow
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

		onBehalfAccount: r.OnBehalfAccount,
		onBehalfUser:    r.OnBehalfUser,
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
	case AIUsageGroupOnBehalfAccount:
		return c.onBehalfAccount
	case AIUsageGroupOnBehalfUser:
		return c.onBehalfUser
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
	// senderBytes is what each payer's combinations cost (usageCombo.payer,
	// a sender or a gateway's caller that names whom it calls for), as size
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

// overflows reports whether a combination an hour does not hold yet is
// counted under hourOverflow instead: when full is set or the sender's
// combinations already cost share bytes (share 0: no share).
func (h *usageHours) overflows(c usageCombo, full bool, share int64) bool {
	if c == hourOverflow {
		return false
	}
	cost := usageAggCost + c.bytes()
	return full || (share > 0 && h.senderBytes[c.payer()]+cost > share)
}

// addTo counts r in hour hr under the combination c, unless the hour was
// pruned.
func (h *usageHours) addTo(hr int64, c usageCombo, r usage.Record) {
	var t usage.Totals
	t.Add(r)
	h.addAgg(hr, c, &usageAgg{totals: t, first: r.At, last: r.At})
}

// addAgg adds the totals of a to hour hr under the combination c, unless
// the hour was pruned.
func (h *usageHours) addAgg(hr int64, c usageCombo, a *usageAgg) {
	if hr < h.prunedBefore {
		return
	}
	m := h.hours[hr]
	if m == nil {
		m = map[usageCombo]*usageAgg{}
		h.hours[hr] = m
	}
	c = h.interned(c)
	b := m[c]
	if b == nil {
		h.senderBytes[c.payer()] += usageAggCost + c.bytes()
		cp := *a
		m[c] = &cp
		h.aggs++
		return
	}
	mergeTotals(&b.totals, a.totals)
	if a.first.Before(b.first) {
		b.first = a.first
	}
	if a.last.After(b.last) {
		b.last = a.last
	}
}

// interned is c with the strings intern holds.
func (h *usageHours) interned(c usageCombo) usageCombo {
	f := c.fields()
	for i, v := range f {
		f[i] = h.str(v)
	}
	return comboFromFields(f)
}

// merge adds o to h, but for the hours h pruned.
func (h *usageHours) merge(o *usageHours) {
	for hr, m := range o.hours {
		for c, a := range m {
			h.addAgg(hr, c, a)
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
	t.NotionalMicros += o.NotionalMicros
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
			h.senderBytes[c.payer()] += usageAggCost + c.bytes()
			for _, v := range c.fields() {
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

// fillIndex fills the indexes from their persisted form
// (ai_usage_persist.go), without holding s.mu over the read: under s.mu it
// opens the read transaction and marks the fill, so that every record
// PutRecord stores from then on is added to the indexes and the read sees
// exactly the totals of the records stored before. It then adds what it
// read. In a store written before v0.41.0 it next counts every record not
// counted yet, in batches under s.mu, and writes the version key; once
// done it marks the indexes ready. Stopped before its end (the store
// closing), it leaves them unready, and the next open goes on.
func (s *AIUsageStore) fillIndex(ctx context.Context) {
	s.mu.Lock()
	txn := s.Store.DB.NewTransaction(false)
	s.index.filling = true
	from := s.index.hours.prunedBefore
	s.mu.Unlock()
	defer txn.Discard()

	counts, hours := newRunCounts(), newUsageHours()
	hours.prune(from)
	keys, err := loadIndexes(ctx, txn, counts, hours)
	if err == nil {
		s.mu.Lock()
		// What has expired goes at the next write or read. What PutRecord
		// added during the read, little beside it, goes into what was read,
		// which becomes the index: nothing is held twice. It was bounded on
		// its own; the two together may pass the limit by that much.
		hours.prune(s.index.hours.prunedBefore)
		counts.merge(s.index.counts)
		hours.merge(s.index.hours)
		s.index.counts, s.index.hours = counts, hours
		s.mu.Unlock()
	}
	read, counted := 0, 0
	if err == nil && !s.byInstance.Load() {
		read, counted, err = s.countStoredRecords(ctx, txn, s.countSince)
		if err == nil {
			s.byInstance.Store(true)
			if s.log != nil {
				s.log.InfoE().Int("records", read).Int("counted", counted).Int("already_counted", read-counted).
					Msg("ai usage store: records counted into the persisted index")
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.index = newUsageIndex()
		return
	}
	s.index.ready = true
	s.noteOverflow()
	if s.log != nil {
		s.log.InfoE().Int("keys", keys).Int("runs", s.index.counts.count(AIRunQuery{})).Msg("ai usage store: index filled")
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
// then. The records of earlier hours may have expired one by one. It
// knows every retention the store was opened with (usageEpochs).
func (s *AIUsageStore) exactFrom(now time.Time) int64 { return s.epochs.exactFrom(now) }

// indexedSummary adds to groups the index's totals of the hours from
// fromHour on and before toHour (0: no end); false while the index is not
// ready, and when it has dropped an hour asked for: the first hour it
// holds moves on by many at once when a shorter retention begins to tell.
func (s *AIUsageStore) indexedSummary(fromHour, toHour int64, fields []string, groups map[string]*AIUsageGroup) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.index.ready {
		return false
	}
	s.dropExpired(s.now())
	if fromHour < s.index.hours.prunedBefore {
		return false
	}
	values := make([]string, len(fields))
	for hr, m := range s.index.hours.hours {
		if hr < fromHour || (toHour != 0 && hr >= toHour) {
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
