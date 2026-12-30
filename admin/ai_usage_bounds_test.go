package admin

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// summaryRuns is the runs of one instance in a summary by instance.
func summaryRuns(t *testing.T, us *AIUsageStore, since time.Time, instanceID string) int64 {
	t.Helper()
	groups, err := us.Summary(since, AIUsageGroupInstance)
	require.NoError(t, err)
	for _, g := range groups {
		if g.Key == instanceID {
			return g.Totals.Runs
		}
	}
	return 0
}

// withoutIndex runs fn as the store answers before its fill has ended.
func withoutIndex(us *AIUsageStore, fn func()) {
	us.mu.Lock()
	saved := us.index
	us.index = newUsageIndex()
	us.mu.Unlock()
	defer func() {
		us.mu.Lock()
		us.index = saved
		us.mu.Unlock()
	}()
	fn()
}

// indexHeld is the bytes of the strings the indexes hold, and their size
// as estimated.
func indexHeld(us *AIUsageStore) (strs int, size int64) {
	us.mu.Lock()
	defer us.mu.Unlock()
	for s := range us.index.hours.intern {
		strs += len(s)
	}
	for _, c := range us.index.counts.combos {
		strs += len(c.instance) + len(c.host) + len(c.account) + len(c.model)
	}
	return strs, us.index.counts.size() + us.index.hours.size()
}

// The summary finds records by id over part of the period and by time
// over the rest, so the collector refuses a record whose id and time are
// more than a minute apart. One within the minute is counted the
// same with the index and without it.
func TestUsageCollectRefusesAnIDThatIsNotItsTime(t *testing.T) {
	us := newTestAIUsageStore(t)
	waitForRunCounts(t, us)
	now := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	key := testSenderKey(t)
	subject := usage.UsageSubjectFor("agent", key)

	// A fresh id, its time three hours and ten minutes ago.
	late := aiTestRecord(now.Add(-3*time.Hour-10*time.Minute), "agent", "h-late", "acct", "m", 1, "")
	late.ID = ulid.MustNew(ulid.Timestamp(now.Add(-time.Second)), rand.Reader).String()
	assert.Equal(t, dropDecode, dropReason(us.handleAIUsageMessage("agents", subject, usageJSON(t, late))))

	// An id of 2020, its time thirty minutes ago.
	early := aiTestRecord(now.Add(-30*time.Minute), "agent", "h-early", "acct", "m", 1, "")
	early.ID = ulid.MustNew(ulid.Timestamp(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)), rand.Reader).String()
	assert.Equal(t, dropDecode, dropReason(us.handleAIUsageMessage("agents", subject, usageJSON(t, early))))

	// An id 59 seconds after its time, which is three hours and ten
	// minutes ago, and one 59 seconds before.
	after := aiTestRecord(now.Add(-3*time.Hour-10*time.Minute), "agent", "h-after", "acct", "m", 1, "")
	after.ID = ulid.MustNew(ulid.Timestamp(after.At.Add(59*time.Second)), rand.Reader).String()
	require.NoError(t, us.handleAIUsageMessage("agents", subject, usageJSON(t, after)))
	before := aiTestRecord(now.Add(-2*time.Hour), "agent", "h-before", "acct", "m", 1, "")
	before.ID = ulid.MustNew(ulid.Timestamp(before.At.Add(-59*time.Second)), rand.Reader).String()
	require.NoError(t, us.handleAIUsageMessage("agents", subject, usageJSON(t, before)))

	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	since := now.Add(-3*time.Hour - 20*time.Minute) // 09:10
	for _, id := range []string{"agent@h-after", "agent@h-before"} {
		assert.Equal(t, int64(1), summaryRuns(t, us, since, id), "%s with the index", id)
		withoutIndex(us, func() {
			assert.Equal(t, int64(1), summaryRuns(t, us, since, id), "%s without the index", id)
		})
	}
}

// The run counts drop a combination (instance, host, account_id, model)
// with its strings once its records have expired.
func TestRunCountsDropExpiredCombinations(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	const n = 500
	for i := 0; i < n; i++ {
		require.NoError(t, us.PutRecord(aiTestRecord(start, "agent", fmt.Sprintf("host-%d", i), "acct", "m", 1, "")))
	}
	// One combination that stays, written later.
	clock.add(90 * time.Minute)
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "host-kept", "acct", "m", 1, "")))
	clock.add(30 * time.Minute)
	total, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, total, "the first 500 have expired")
	kept, err := us.CountRuns(AIRunQuery{Host: "host-kept"})
	require.NoError(t, err)
	assert.Equal(t, 1, kept)

	us.mu.Lock()
	combos := len(us.index.counts.combos)
	us.mu.Unlock()
	assert.Equal(t, 1, combos, "the combinations of the expired records are gone")
}

// What the indexes hold is bounded: a publisher that writes new
// values into every record, within its rate, fills its own share of the
// limit and no more. Its records past the share are counted under
// usageOverflow, the index stays on for every reader, the totals add up,
// and another sender's new values are still counted as themselves.
func TestUsageIndexIsBounded(t *testing.T) {
	const limit = 4 << 20
	dir := t.TempDir() + "/ai_usage.db"
	us, err := newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	key, other := testSenderKey(t), testSenderKey(t)
	rnd := func(n int) string {
		b := make([]byte, n/2)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}

	const n = 3000 // one minute of one sender at its rate
	var maxSize int64
	for i := 0; i < n; i++ {
		if i > 0 && i%50 == 0 {
			clock.add(time.Second)
		}
		at := clock.now()
		r := usage.Record{
			ID: ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(), Instance: "agent", Host: rnd(1200), At: at,
			RunRecord: ai.RunRecord{AccountID: rnd(800), UserID: rnd(1200), Model: rnd(1000), Alias: rnd(1000),
				Operation: rnd(800), Provider: rnd(800), Turns: 1},
		}
		data := usageJSON(t, r)
		require.LessOrEqual(t, len(data), maxCollectedUsageBytes)
		require.NoError(t, us.handleAIUsageMessage("agents", usage.UsageSubjectFor("agent", key), data), "record %d", i)
		_, size := indexHeld(us)
		maxSize = max(maxSize, size)
	}
	_, size := indexHeld(us)
	t.Logf("%d records; the index held at most %d bytes as estimated", n, maxSize)
	assert.LessOrEqual(t, maxSize, int64(2*limit/usageSenderShares+32<<10), "one sender's share of each index, and one record")

	// Another sender's record, an hour later, is counted as itself.
	clock.add(time.Hour)
	at := clock.now()
	honest := usage.Record{ID: ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(), Instance: "agent", Host: "honest", At: at,
		RunRecord: ai.RunRecord{AccountID: "acct", Model: "m", Turns: 1}}
	require.NoError(t, us.handleAIUsageMessage("agents", usage.UsageSubjectFor("agent", other), usageJSON(t, honest)))
	us.mu.Lock()
	ready := us.index.ready
	us.mu.Unlock()
	assert.True(t, ready, "the index stays on")
	_, after := indexHeld(us)
	assert.Less(t, after-size, int64(8<<10), "the honest record adds its own combination")

	check := func(us *AIUsageStore) {
		t.Helper()
		total, err := us.CountRuns(AIRunQuery{})
		require.NoError(t, err)
		assert.Equal(t, n+1, total)
		kept, err := us.CountRuns(AIRunQuery{Host: "honest"})
		require.NoError(t, err)
		assert.Equal(t, 1, kept, "a filtered count is exact")
		groups, err := us.Summary(start.Add(-time.Hour), AIUsageGroupSender+","+AIUsageGroupInstance)
		require.NoError(t, err)
		var runs int64
		bySender := map[string]int64{}
		for _, g := range groups {
			runs += g.Totals.Runs
			bySender[g.Values[AIUsageGroupSender]] += g.Totals.Runs
		}
		assert.Equal(t, int64(n+1), runs, "the totals add up")
		assert.EqualValues(t, 1, bySender[other], "the other sender's record is its own")
		assert.Positive(t, bySender[usageOverflow], "the flood past its share is counted under %s", usageOverflow)
	}
	check(us)
	require.NoError(t, us.Close())

	// A store opened on these records fills within the bounds too, and
	// answers the same.
	us, err = newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	us.now = clock.now
	select {
	case <-us.fillDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the fill did not end")
	}
	us.mu.Lock()
	ready = us.index.ready
	us.mu.Unlock()
	assert.True(t, ready)
	_, size = indexHeld(us)
	assert.LessOrEqual(t, size, int64(2*limit/usageSenderShares+32<<10))
	check(us)
}

// Records with the few values honest use gives stay well within the
// default limit.
func TestUsageIndexKeepsHonestUse(t *testing.T) {
	us := newTestAIUsageStore(t)
	waitForRunCounts(t, us)
	now := time.Now().UTC()
	aliases := []string{"embed", "rerank", "chat", "claude", "a5", "a6", "a7", "a8"}
	for i := 0; i < 2000; i++ {
		r := aiTestRecord(now.Add(time.Duration(i-2000)*time.Minute), "gateway", "hub", "acct", "vendor/"+aliases[i%8], 1, "")
		r.Alias = aliases[i%8]
		r.UserID = fmt.Sprintf("identity-%d", i%5)
		require.NoError(t, us.PutRecord(r))
	}
	_, size := indexHeld(us)
	t.Logf("2,000 records over 33 hours: %d bytes as estimated", size)
	us.mu.Lock()
	ready := us.index.ready
	overflowing := us.index.counts.overflowing()
	us.mu.Unlock()
	assert.False(t, overflowing)
	assert.True(t, ready)
	assert.Less(t, size, int64(usageIndexMaxBytes/50))
}

// The hours of the summary's index are dropped as records are written, not
// only by a summary read: a hub whose Usage page nobody opens keeps no
// hour past the retention.
func TestUsageIndexHoursGoWithoutARead(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	for i := 0; i < 100; i++ {
		at := start.Add(time.Duration(i) * time.Minute)
		clock.mu.Lock()
		clock.t = at
		clock.mu.Unlock()
		require.NoError(t, us.PutRecord(aiTestRecord(at, "agent", fmt.Sprintf("host-%d", i), "acct", "m", 1, "")))
	}
	clock.mu.Lock()
	clock.t = start.Add(10 * time.Hour)
	clock.mu.Unlock()
	// Records and heartbeats keep coming; no summary is read.
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "host-now", "acct", "m", 1, "")))
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, n)

	us.mu.Lock()
	hours, strs := len(us.index.hours.hours), len(us.index.hours.intern)
	us.mu.Unlock()
	assert.LessOrEqual(t, hours, 2, "hours held ten hours later with a retention of one hour")
	assert.Less(t, strs, 20, "strings held of records long expired")
}

// senderRecord is a record that the holder of key reported over NATS in the
// account agents, as collect stamps it.
func senderRecord(at time.Time, key, host, userID string) usage.Record {
	r := aiTestRecord(at, "agent", host, "acct", "m", 1, "")
	r.SourceAccount, r.Sender, r.UserID = "agents", key, userID
	return r
}

// putAll stores recs past the collector's rate, which bounds a sender's haste
// and not its variety.
func putAll(t *testing.T, us *AIUsageStore, recs ...usage.Record) {
	t.Helper()
	us.mu.Lock()
	defer us.mu.Unlock()
	for _, err := range us.storeRecords(recs) {
		require.NoError(t, err)
	}
}

// heldCombos is what the indexes hold of each payer of the summary's
// combinations and of each sender of the run counts, in combinations, and
// the hosts the run counts know.
func heldCombos(us *AIUsageStore) (hours, counts map[string]int, hosts map[string]bool) {
	us.mu.Lock()
	defer us.mu.Unlock()
	hours, counts, hosts = map[string]int{}, map[string]int{}, map[string]bool{}
	for _, m := range us.index.hours.hours {
		for c := range m {
			if c != hourOverflow {
				hours[c.payer()]++
			}
		}
	}
	for i, c := range us.index.counts.combos {
		hosts[c.host] = true
		if c != runOverflow {
			counts[us.index.counts.owners[i]]++
		}
	}
	return hours, counts, hosts
}

// The share of a sender shrinks as the index fills, so that senders whose
// records each name a new user, or a new user and a new host, leave an
// eighth of it to the installation's own records, however many they are and
// whether they come one after the other or together. An own record with a new
// host and a new model is counted under them after any of them, in the
// summary and in the run counts, and the totals add up.
func TestNoNumberOfSendersFillsTheUsageIndex(t *testing.T) {
	const limit, senders, each = 512 << 10, 16, 200
	for _, tc := range []struct{ together, hosts bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("together=%v/hosts=%v", tc.together, tc.hosts), func(t *testing.T) {
			dir := t.TempDir() + "/ai_usage.db"
			us, err := newAIUsageStore(dir, 0, nil, limit)
			require.NoError(t, err)
			waitForRunCounts(t, us)
			hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
			us.now = func() time.Time { return hour.Add(time.Hour) }
			keys := make([]string, senders)
			for i := range keys {
				keys[i] = testSenderKey(t)
			}
			own := map[string]int64{}
			var batch []usage.Record
			for i := range senders * each {
				sender := i / each
				if tc.together {
					sender = i % senders
				}
				host := "elsewhere"
				if tc.hosts {
					host = fmt.Sprintf("made-up-%d", i)
				}
				batch = append(batch, senderRecord(hour.Add(time.Duration(i)*500*time.Millisecond), keys[sender], host, fmt.Sprintf("made-up-%d", i)))
				if len(batch) == each {
					// The installation's own, after each sender or each round.
					model := fmt.Sprintf("model-%02d", len(own))
					own[model] = 1
					batch = append(batch, aiTestRecord(hour.Add(50*time.Minute), "admin_service", "host-of-"+model, "home", model, 1, ""))
					putAll(t, us, batch...)
					batch = batch[:0]
				}
			}

			check := func(us *AIUsageStore) {
				t.Helper()
				_, size := indexHeld(us)
				inHours, inCounts, hosts := heldCombos(us)
				var perHours, perCounts []int
				for _, k := range keys {
					perHours, perCounts = append(perHours, inHours[k]), append(perCounts, inCounts[k])
				}
				t.Logf("the index holds %d of %d bytes as estimated; combinations of each sender: %v, run counts %v", size, limit, perHours, perCounts)
				assert.LessOrEqual(t, size, int64(limit-limit/8+(16<<10)), "seven eighths, and the installation's own")

				groups, err := us.Summary(hour, "model,sender")
				require.NoError(t, err)
				var total int64
				got := map[string]int64{}
				for _, g := range groups {
					total += g.Totals.Runs
					if g.Values["sender"] == "" {
						got[g.Values["model"]] = g.Totals.Runs
					}
				}
				assert.Equal(t, own, got, "the installation's own records are counted under their models")
				assert.EqualValues(t, senders*each+len(own), total, "the totals add up")
				for model := range own {
					assert.True(t, hosts["host-of-"+model], "the run counts have the own record of %s", model)
				}
				if tc.together {
					for i := range keys {
						assert.Greater(t, perHours[i], 10, "senders at one time have like shares")
					}
					return
				}
				assert.Equal(t, perHours[0], perHours[1], "a whole share while there is room")
				for i := 1; i < senders; i++ {
					assert.LessOrEqual(t, perHours[i], perHours[i-1], "sender %d has no more than the one before", i)
				}
			}
			check(us)
			require.NoError(t, us.Close())
			us, err = newAIUsageStore(dir, 0, nil, limit)
			require.NoError(t, err)
			defer us.Close()
			waitForRunCounts(t, us)
			check(us)
		})
	}
}

// The callers of the gateway stop at three quarters of the index and the
// senders at seven eighths: whatever the callers name, a sender that comes
// after them is counted as itself, and past what the senders may fill the
// installation's own records still are.
func TestCallersOfTheGatewayLeaveTheSendersRoom(t *testing.T) {
	const limit, callers, senders, each = 512 << 10, 16, 16, 200
	us, err := newAIUsageStore(t.TempDir()+"/ai_usage.db", 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	us.now = func() time.Time { return hour.Add(time.Hour) }
	for caller := range callers {
		var recs []usage.Record
		for i := range each {
			r := onBehalfRecord(hour.Add(time.Duration(i)*time.Second), "acct", fmt.Sprintf("made-up-%d-%d", caller, i))
			r.UserID = fmt.Sprintf("caller-%02d", caller)
			recs = append(recs, r)
		}
		putAll(t, us, recs...)
	}
	honest := testSenderKey(t)
	var recs []usage.Record
	for i := range 20 {
		recs = append(recs, senderRecord(hour.Add(time.Duration(i)*time.Second), honest, "elsewhere", fmt.Sprintf("someone-%d", i)))
	}
	putAll(t, us, recs...)
	inHours, inCounts, _ := heldCombos(us)
	assert.Equal(t, 20, inHours[honest], "a sender after the callers is counted as itself")
	assert.Equal(t, 1, inCounts[honest])

	for range senders {
		key := testSenderKey(t)
		recs = recs[:0]
		for i := range each {
			recs = append(recs, senderRecord(hour.Add(time.Duration(i)*time.Second), key, fmt.Sprintf("host-%s-%d", key[:8], i), fmt.Sprintf("made-up-%d", i)))
		}
		putAll(t, us, recs...)
	}
	putAll(t, us, aiTestRecord(hour.Add(50*time.Minute), "admin_service", "hub", "home", "new-model", 1, ""))
	_, size := indexHeld(us)
	assert.LessOrEqual(t, size, int64(limit-limit/8+(16<<10)), "seven eighths, and the installation's own")
	groups, err := us.Summary(hour, "model,sender")
	require.NoError(t, err)
	assert.EqualValues(t, 1, runsByKey(groups)["new-model|"], "the own record is counted under its model")
	_, _, hosts := heldCombos(us)
	assert.True(t, hosts["hub"], "and in the run counts")
}

// An index that holds more than the senders may fill, as one written before
// their share shrank can, is opened as it is: the combinations it has go on,
// a sender's new one counts as other in the summary and in the run counts,
// and the installation's own are still counted as themselves.
func TestAnIndexFullerThanSendersMayFillTakesNoNewSender(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := newAIUsageStore(dir, 0, nil, 1<<20)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	key, late := testSenderKey(t), testSenderKey(t)
	const n = 100
	var recs []usage.Record
	for i := range n {
		recs = append(recs, senderRecord(hour.Add(time.Duration(i)*time.Second), key, "elsewhere", fmt.Sprintf("user-%d", i)))
	}
	putAll(t, us, recs...)
	_, held := indexHeld(us)
	require.NoError(t, us.Close())

	// The same store with a bound of which that is nine tenths.
	us, err = newAIUsageStore(dir, 0, nil, held*10/9)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	own := aiTestRecord(hour.Add(52*time.Minute), "admin_service", "hub", "home", "new-model", 1, "")
	putAll(t, us,
		senderRecord(hour.Add(50*time.Minute), key, "elsewhere", "user-0"),
		senderRecord(hour.Add(51*time.Minute), late, "somewhere", "someone"),
		own)

	groups, err := us.Summary(hour, "sender,model")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{key + "|m": n + 1, usageOverflow + "|" + usageOverflow: 1, "|new-model": 1}, runsByKey(groups))
	_, _, hosts := heldCombos(us)
	assert.Equal(t, map[string]bool{"elsewhere": true, usageOverflow: true, "hub": true}, hosts, "the hosts of the run counts")
	count, err := us.CountRuns(AIRunQuery{Host: "somewhere"})
	require.NoError(t, err)
	assert.Equal(t, 1, count, "a count with a filter is exact, from the records")
}

// The records of the installation's gateway in a process of its own come
// under one sender's key and take no sender's share, neither in the summary
// nor in the run counts: where a sender's new combination counts as other,
// because the senders hold all they may fill, the gateway's are counted as
// themselves.
func TestAGatewayApartIsCountedPastWhatTheSendersMayFill(t *testing.T) {
	const limit, senders, each = 512 << 10, 16, 200
	us, err := newAIUsageStore(t.TempDir()+"/ai_usage.db", 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	us.now = func() time.Time { return hour.Add(time.Hour) }
	for sender := range senders {
		key := testSenderKey(t)
		var recs []usage.Record
		for i := range each {
			name := fmt.Sprintf("made-up-%d-%d", sender, i)
			recs = append(recs, senderRecord(hour.Add(time.Duration(i)*time.Second), key, name, name))
		}
		putAll(t, us, recs...)
	}

	late, gw := testSenderKey(t), testSenderKey(t)
	putAll(t, us, senderRecord(hour.Add(50*time.Minute), late, "late", "someone"))
	r := aiTestRecord(hour.Add(51*time.Minute), gateway.UsageInstance, "gateway-host", "home", "new-model", 1, "")
	r.UserID = "caller"
	_, _, reason, err := us.collectFrom("home", gw, usage.UsageSubjectFor(gateway.UsageInstance, gw), usageJSON(t, r), true)
	require.NoError(t, err)
	require.Empty(t, reason)

	groups, err := us.Summary(hour, "sender,model,identity")
	require.NoError(t, err)
	assert.EqualValues(t, 1, runsByKey(groups)[gw+"|new-model|caller"], "the gateway's record in the summary")
	inHours, inCounts, hosts := heldCombos(us)
	assert.Zero(t, inHours[late], "a sender's new combination in the summary")
	assert.Zero(t, inCounts[late], "and in the run counts")
	assert.True(t, hosts["gateway-host"], "the gateway's in the run counts")
}
