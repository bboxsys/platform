package admin

import (
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agedStore is a usage store whose days pass at once: its clock is moved
// by hand, and what has expired by that clock is deleted as Badger would.
type agedStore struct {
	t   *testing.T
	dir string
	mu  sync.Mutex
	at  time.Time
	us  *AIUsageStore
	// expires is when each key goes, by the store's clock; version is that
	// of the newest key seen.
	expires map[string]time.Time
	version uint64
}

func newAgedStore(t *testing.T, at time.Time) *agedStore {
	return &agedStore{t: t, dir: t.TempDir() + "/ai_usage.db", at: at, expires: map[string]time.Time{}}
}

func (a *agedStore) now() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.at
}

func (a *agedStore) open(retention time.Duration) {
	a.t.Helper()
	us, err := openAIUsageStore(a.dir, retention, logger.NewLoggerWithHook("unit_testing", "ai_usage", &messageHook{}), usageIndexMaxBytes, a.now)
	require.NoError(a.t, err)
	<-us.fillDone
	a.us = us
	a.note()
}

func (a *agedStore) close() {
	a.t.Helper()
	a.note()
	require.NoError(a.t, a.us.Close())
}

// note takes down when the keys written since the last note expire.
func (a *agedStore) note() {
	a.t.Helper()
	wall, now := time.Now(), a.now()
	require.NoError(a.t, a.us.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		opts.SinceTs = a.version
		it := txn.NewIterator(opts)
		defer it.Close()
		newest := a.version
		for it.Rewind(); it.Valid(); it.Next() {
			item := it.Item()
			newest = max(newest, item.Version())
			if e := item.ExpiresAt(); e != 0 {
				a.expires[string(item.Key())] = now.Add(time.Unix(int64(e), 0).Sub(wall))
			}
		}
		a.version = newest
		return nil
	}))
}

// pass moves the clock and drops what has expired.
func (a *agedStore) pass(d time.Duration) {
	a.t.Helper()
	a.note()
	a.mu.Lock()
	a.at = a.at.Add(d)
	now := a.at
	a.mu.Unlock()
	var gone [][]byte
	for key, at := range a.expires {
		if !at.After(now) {
			gone = append(gone, []byte(key))
			delete(a.expires, key)
		}
	}
	if len(gone) > 0 {
		require.NoError(a.t, a.us.Store.DeleteKeys(gone))
	}
}

// records counts the records held.
func (a *agedStore) records() int {
	a.t.Helper()
	n, err := a.us.countRecordKeys()
	require.NoError(a.t, err)
	return n
}

// check compares the summary and the counts with a walk of the records.
func (a *agedStore) check(when string) {
	a.t.Helper()
	now := a.now()
	for _, since := range []time.Time{{}, now.Add(-100 * time.Hour), now.Add(-30 * time.Hour), now.Add(-90 * time.Minute)} {
		for _, group := range []string{"day", "instance,on_behalf_user"} {
			got, err := a.us.Summary(since, group)
			require.NoError(a.t, err)
			require.Equal(a.t, walkedSummary(a.t, a.us, since, group), got, "%s: since %v, group %s", when, since, group)
		}
	}
	// A record may be counted up to a minute after it expired, never less.
	counted, ok := a.us.countedRuns(AIRunQuery{})
	require.True(a.t, ok)
	require.GreaterOrEqual(a.t, counted, a.records(), when)
}

func (a *agedStore) put(at time.Time, cost int64, notional bool) {
	a.t.Helper()
	r := aiTestRecord(at, "agent", "h1", "acct", "m", cost, "")
	r.Usage.CostMicros, r.Notional, r.OnBehalfUser = cost, notional, fmt.Sprintf("u%d", cost%2)
	require.NoError(a.t, a.us.PutRecord(r))
}

// The retention may be another at each open, longer or shorter: a record
// keeps the life it was written with, and the summary is the walk's at
// every hour after the change, the records that arrive days late among
// them.
func TestASummaryHoldsAcrossAChangeOfRetention(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name       string
		retentions []time.Duration // one per 40 hours
	}{
		{"longer", []time.Duration{day, 4 * day}},
		{"shorter", []time.Duration{4 * day, day}},
		{"shorter and longer again", []time.Duration{4 * day, day, 4 * day}},
		{"longer and shorter again", []time.Duration{day, 5 * day, day, 2 * day}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a := newAgedStore(t, time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC))
			rng := rand.New(rand.NewPCG(1, uint64(len(c.name))))
			n := int64(0)
			for _, retention := range c.retentions {
				a.open(retention)
				a.check("after the open")
				for step := range 8 {
					for range 6 {
						n++
						now := a.now()
						at := now.Add(-time.Duration(rng.Int64N(int64(5 * time.Hour))))
						if rng.IntN(4) == 0 { // late, by up to the retention
							at = now.Add(-time.Duration(rng.Int64N(int64(retention))))
						}
						a.put(at, n, n%3 == 0)
					}
					a.check(fmt.Sprintf("retention %s, step %d", retention, step))
					a.pass(5*time.Hour + time.Duration(rng.IntN(50))*time.Minute)
					a.check(fmt.Sprintf("retention %s, after step %d", retention, step))
				}
				a.close()
			}
			// Nothing more is written, and all of it runs out.
			last := c.retentions[len(c.retentions)-1]
			a.open(last)
			held := a.records()
			require.Positive(t, held)
			for step := range 24 {
				a.pass(7 * time.Hour)
				a.check(fmt.Sprintf("running out, step %d", step))
			}
			require.Zero(t, a.records())
			a.close()
		})
	}
}

// A record that arrives late, after the retention was made shorter, does
// not take its hour's totals from the disk before the hour's other
// records have gone.
func TestALateRecordDoesNotShortenItsHour(t *testing.T) {
	a := newAgedStore(t, time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC))
	a.open(96 * time.Hour)
	hour := a.now()
	a.put(hour, 2, false)
	a.pass(10 * time.Hour)
	a.close()

	a.open(24 * time.Hour)
	a.put(hour, 4, false)
	a.pass(18 * time.Hour) // past the hour's 26 hours of the shorter one
	a.check("before a restart")
	a.close()
	a.open(24 * time.Hour)
	require.Equal(t, 2, a.records())
	require.LessOrEqual(t, a.us.exactFrom(a.now()), hourOf(hour), "the hour is still read from the index")
	a.check("after a restart")
	a.close()
}

// A record keeps the life it was written with, and one written after the
// change has the new one.
func TestARecordKeepsTheLifeItWasWrittenWith(t *testing.T) {
	a := newAgedStore(t, time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC))
	a.open(24 * time.Hour)
	a.put(a.now(), 1, false)
	a.pass(time.Hour)
	a.close()

	a.open(72 * time.Hour)
	a.put(a.now(), 2, false)
	a.pass(24 * time.Hour)
	assert.Equal(t, 1, a.records(), "the first went after its 24 hours")
	a.pass(47 * time.Hour)
	assert.Equal(t, 1, a.records())
	a.pass(2 * time.Hour)
	assert.Zero(t, a.records())
	a.close()
}

// A store that names no retention (an earlier version's) gives it by the
// expiry of what it wrote: opened with a longer one, its hours are read
// as the shorter one lets them.
func TestTheRetentionOfAnEarlierVersionsStoreIsReadFromItsKeys(t *testing.T) {
	for _, records := range []bool{false, true} {
		t.Run(map[bool]string{false: "from the hours", true: "from the records"}[records], func(t *testing.T) {
			a := newAgedStore(t, time.Now().UTC())
			a.open(24 * time.Hour)
			for i := range 20 {
				a.put(a.now().Add(-time.Duration(i)*time.Hour), int64(i), false)
			}
			// As the earlier version left it.
			require.NoError(t, a.us.Store.Update(func(tx *store.Tx) error {
				return tx.Delete(aiUsageRetentionKey)
			}))
			if records {
				a.note()
				var keys [][]byte
				for key := range a.expires {
					if key[:4] != aiUsageRecordPrefix {
						keys = append(keys, []byte(key))
						delete(a.expires, key)
					}
				}
				keys = append(keys, []byte(aiUsageVersionKey))
				require.NoError(t, a.us.Store.DeleteKeys(keys))
			}
			a.close()

			a.open(100 * time.Hour)
			require.Len(t, a.us.epochs, 2)
			assert.InDelta(t, (24 * time.Hour).Seconds(), a.us.epochs[0].Retention, 3*retentionSlack.Seconds())
			assert.Equal(t, int64((100*time.Hour)/time.Second), a.us.epochs[1].Retention)
			for step := range 6 {
				a.check(fmt.Sprintf("step %d", step))
				a.pass(6 * time.Hour)
			}
			a.close()
		})
	}
}

// One retention is one epoch, however often the store opens, and an epoch
// goes once a later one has begun to expire.
func TestTheEpochsOfAStore(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC)
	es := usageEpochs(nil).next(now, 90*day)
	assert.Equal(t, usageEpochs{{Retention: 90 * 86400}}, es)
	assert.Equal(t, es, es.next(now.Add(day), 90*day))
	// What it was with one retention: the hour after now less that.
	assert.Equal(t, hourOf(now.Add(-90*day).Add(collectAhead+time.Second))+1, es.exactFrom(now))
	assert.Equal(t, time.Unix((100+2)*3600, 0).Add(90*day), es.hourEnd(100))

	es = es.next(now, 365*day)
	require.Len(t, es, 2)
	assert.Equal(t, es, es.next(now.Add(200*day), 365*day), "the first epoch bounds the second's hours until those expire")
	later := now.Add(400 * day)
	before := es.exactFrom(later)
	es = es.next(later, 365*day)
	require.Len(t, es, 1)
	assert.Equal(t, before, es.exactFrom(later), "dropping it moves nothing")

	// The stored form.
	v, err := json.Marshal(usageEpochs{{Retention: 1}, {Since: 5, Retention: 2}})
	require.NoError(t, err)
	assert.JSONEq(t, `[{"since":0,"retention":1},{"since":5,"retention":2}]`, string(v))
}

// AddRecord says whether a record was new, and PutRecord takes the same
// record twice without a word.
func TestAddRecordSaysWhatWasNew(t *testing.T) {
	us := newTestAIUsageStore(t)
	r := aiTestRecord(time.Now(), "agent", "h1", "acct", "m", 5, "")
	added, err := us.AddRecord(r)
	require.NoError(t, err)
	assert.True(t, added)
	added, err = us.AddRecord(r)
	require.NoError(t, err)
	assert.False(t, added, "the same id again")
	require.NoError(t, us.PutRecord(r))

	// One older than the retention is kept as well, and counted.
	old := aiTestRecord(time.Now().Add(-400*24*time.Hour), "agent", "h1", "acct", "m", 7, "")
	added, err = us.AddRecord(old)
	require.NoError(t, err)
	assert.True(t, added)
	groups, err := us.Summary(time.Time{}, "instance")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, int64(2), groups[0].Totals.Runs)
	assert.Equal(t, int64(12), groups[0].Totals.Usage.InputTokens)

	added, err = us.AddRecord(usage.Record{Instance: "agent"})
	assert.Error(t, err)
	assert.False(t, added)

	// The reads find a record by its id's time: one of another time, or of
	// none, would be missing from a summary that starts between the two.
	for name, id := range map[string]string{
		"another time":  ulid.MustNew(ulid.Timestamp(time.Now().Add(-48*time.Hour)), crand.Reader).String(),
		"no ULID":       "3f9a-export-7",
		"in lower case": strings.ToLower(ulid.MustNew(ulid.Timestamp(time.Now()), crand.Reader).String()),
	} {
		r := aiTestRecord(time.Now(), "agent", "h1", "acct", "m", 5, "")
		r.ID = id
		added, err = us.AddRecord(r)
		assert.Error(t, err, name)
		assert.False(t, added, name)
	}
	assert.Equal(t, 2, mustCountRuns(t, us))
}

func mustCountRuns(t *testing.T, us *AIUsageStore) int {
	t.Helper()
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	return n
}

// A record dated ahead, by an exporter whose clock is, is held until its
// hour is walked, so that the summary never counts one that has expired.
func TestARecordDatedAheadIsHeldAsLongAsItsHourIsCounted(t *testing.T) {
	a := newAgedStore(t, time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC))
	a.open(48 * time.Hour)
	a.put(a.now(), 2, false)
	a.put(a.now().Add(20*time.Hour), 4, false)
	for step := range 16 {
		a.pass(5 * time.Hour)
		a.check(fmt.Sprintf("step %d", step))
	}
	assert.Zero(t, a.records())
	a.close()
}

// Once a shorter retention begins to tell, the first hour the index holds
// moves on by all the hours before the change at once. A summary that had
// taken an earlier one walks the records instead of missing those hours,
// and an open does not read them from the disk.
func TestTheHoursBeforeAShorterRetentionAreLeftOut(t *testing.T) {
	a := newAgedStore(t, time.Date(2026, 1, 5, 8, 20, 0, 0, time.UTC))
	a.open(96 * time.Hour)
	for i := range 30 {
		a.put(a.now().Add(-time.Duration(i)*time.Hour), int64(i), i%3 == 0)
	}
	a.close()
	a.open(24 * time.Hour)
	a.put(a.now(), 100, false)
	a.pass(23 * time.Hour)
	from := a.us.exactFrom(a.now())
	fields := []string{AIUsageGroupInstance}
	groups := map[string]*AIUsageGroup{}
	require.True(t, a.us.indexedSummary(from, 0, fields, groups))
	require.EqualValues(t, 31, groups["agent@h1"].Totals.Runs)
	a.pass(3 * time.Hour)
	assert.False(t, a.us.indexedSummary(from, 0, fields, map[string]*AIUsageGroup{}), "the hours of before the change are gone from the index")
	a.check("after the change tells")
	a.close()

	a.open(24 * time.Hour)
	a.check("opened again")
	txn := a.us.Store.DB.NewTransaction(false)
	defer txn.Discard()
	read := func(from int64) int {
		hours := newUsageHours()
		hours.prune(from)
		n, err := loadIndexes(t.Context(), txn, newRunCounts(), hours)
		require.NoError(t, err)
		return n
	}
	first := a.us.exactFrom(a.now()) - 1
	assert.Equal(t, read(math.MinInt64)-read(first), 30, "the hours before are on disk and stay unread")
	a.close()
}

// A notional cost is never money spent: every answer of the store keeps
// it apart, the index and the walk alike, and its tokens count as any.
func TestANotionalCostIsNeverSpent(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us := openUsageStore(t, dir, 0, &messageHook{})
	now := time.Now().UTC()
	for i := range 40 {
		r := aiTestRecord(now.Add(-time.Duration(i)*17*time.Minute), "gateway", "h1", "acct", fmt.Sprintf("m%d", i%2), 10, "")
		r.SessionID = "s1"
		r.Usage.CostMicros, r.Usage.CostReported, r.Notional = 100, true, i%4 == 0
		require.NoError(t, us.PutRecord(r))
	}
	check := func(when string) {
		for _, since := range []time.Time{{}, now.Add(-5*time.Hour - 7*time.Minute)} {
			for _, group := range []string{"instance", "model,day"} {
				got, err := us.Summary(since, group)
				require.NoError(t, err)
				assert.Equal(t, walkedSummary(t, us, since, group), got, when)
			}
		}
		groups, err := us.Summary(time.Time{}, "instance")
		require.NoError(t, err)
		require.Len(t, groups, 1)
		assert.Equal(t, int64(3000), groups[0].Totals.Usage.CostMicros, when)
		assert.Equal(t, int64(1000), groups[0].Totals.NotionalMicros, when)
		assert.Equal(t, int64(400), groups[0].Totals.Usage.InputTokens, when)
		instances, err := us.Instances()
		require.NoError(t, err)
		require.Len(t, instances, 1)
		assert.Equal(t, groups[0].Totals, instances[0].Totals, when)
		sessions, err := us.Sessions(AISessionQuery{})
		require.NoError(t, err)
		require.Len(t, sessions, 1)
		assert.Equal(t, int64(3000), sessions[0].Usage.CostMicros, when)
	}
	check("as stored")
	require.NoError(t, us.Close())
	us = openUsageStore(t, dir, 0, &messageHook{})
	defer us.Close()
	check("opened again")
	recs, _, err := us.RunsPage(AIRunQuery{})
	require.NoError(t, err)
	assert.True(t, recs[0].Notional)
	assert.Equal(t, int64(100), recs[0].Usage.CostMicros, "the record itself says what it was told")
}
