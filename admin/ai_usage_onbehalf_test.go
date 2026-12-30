package admin

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onBehalfRecord is a gateway call an assistant's key made for a user.
func onBehalfRecord(at time.Time, account, userID string) usage.Record {
	r := aiTestRecord(at, gateway.UsageInstance, "hub", "home", "m", 10, "")
	r.UserID, r.Alias, r.Usage.CostMicros = "assistant", "sonnet", 5
	r.OnBehalfAccount, r.OnBehalfUser = account, userID
	return r
}

func runsByKey(groups []AIUsageGroup) map[string]int64 {
	out := map[string]int64{}
	for _, g := range groups {
		out[g.Key] = g.Totals.Runs
	}
	return out
}

// onBehalfGroups are the groupings these tests compare with the walk.
var onBehalfGroups = []string{
	"on_behalf_account", "on_behalf_user", "on_behalf_account,on_behalf_user", "day,on_behalf_user",
	"identity,on_behalf_account", "instance,identity,account,alias,model,sender,on_behalf_account,on_behalf_user",
	"instance,identity,account,alias,operation,model,provider,sender",
}

func assertOnBehalfMatchesTheWalk(t *testing.T, us *AIUsageStore, since time.Time) {
	t.Helper()
	for _, group := range onBehalfGroups {
		got, err := us.Summary(since, group)
		require.NoError(t, err)
		assert.Equal(t, walkedSummary(t, us, since, group), got, group)
	}
}

// A summary groups by whom a call was made for, by each field alone and
// combined, with a record that names no one in the empty group, and
// answers the same from the index, from the index read back at an open,
// and from a walk.
func TestAIUsageGroupsByOnBehalf(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us := openUsageStore(t, dir, 0, &messageHook{})
	now := time.Now().UTC()
	since := now.Add(-48 * time.Hour)
	for i := 0; i < 60; i++ {
		// Six hours, two accounts, three users; every fifth names no one.
		at := now.Add(-time.Duration(i*6+1) * time.Minute)
		r := onBehalfRecord(at, fmt.Sprintf("acct%d", i%2), fmt.Sprintf("user%d", i%3))
		if i%5 == 0 {
			r.OnBehalfAccount, r.OnBehalfUser = "", ""
		}
		require.NoError(t, us.PutRecord(r))
	}
	check := func(us *AIUsageStore) {
		t.Helper()
		byAccount, err := us.Summary(since, AIUsageGroupOnBehalfAccount)
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"": 12, "acct0": 24, "acct1": 24}, runsByKey(byAccount))
		byUser, err := us.Summary(since, AIUsageGroupOnBehalfUser)
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{"": 12, "user0": 16, "user1": 16, "user2": 16}, runsByKey(byUser))
		both, err := us.Summary(since, "identity,on_behalf_account,on_behalf_user")
		require.NoError(t, err)
		require.Len(t, both, 7)
		for _, g := range both {
			assert.Equal(t, "assistant", g.Values["identity"])
			assert.Equal(t, g.Key, "assistant|"+g.Values["on_behalf_account"]+"|"+g.Values["on_behalf_user"])
			assert.Equal(t, 5*g.Totals.Runs, g.Totals.Usage.CostMicros)
		}
		assertOnBehalfMatchesTheWalk(t, us, since)
	}
	check(us)
	page, _, err := us.RunsPage(AIRunQuery{Limit: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{"", "acct1"}, []string{page[0].OnBehalfAccount, page[1].OnBehalfAccount}, "the runs carry the fields")
	require.NoError(t, us.Close())
	us = openUsageStore(t, dir, 0, &messageHook{})
	defer us.Close()
	check(us)
}

// A store written before the fields existed holds its hours as
// combinations of eight values. They read as the empty group at the next
// open, without another count of the records, and a new record of the
// same hour that names no one goes on in the value already stored.
func TestAIUsageOnBehalfOfOlderRecords(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	hook := &messageHook{}
	us := openUsageStore(t, dir, 0, hook)
	now := time.Now().UTC()
	since := now.Add(-48 * time.Hour)
	const old = 40
	at := func(i int) time.Time { return now.Add(-time.Duration(i*7+1) * time.Minute) }
	for i := 0; i < old; i++ {
		require.NoError(t, us.PutRecord(onBehalfRecord(at(i), "", "")))
	}
	hourKeys := func() []string {
		var keys []string
		require.NoError(t, us.Store.DB.View(func(txn *badger.Txn) error {
			opts := badger.DefaultIteratorOptions
			opts.Prefix = []byte(aiUsageHourPrefix)
			it := txn.NewIterator(opts)
			defer it.Close()
			for it.Rewind(); it.Valid(); it.Next() {
				keys = append(keys, string(it.Item().Key()))
			}
			return nil
		}))
		return keys
	}
	keys := hourKeys()
	require.NotEmpty(t, keys)
	require.NoError(t, us.Close())

	// Put the hours as the version before wrote them: the same keys, and
	// eight values in each combination.
	st, err := store.NewStore(&store.Options{Location: dir, Application: "blackbox", Component: "ai_usage_store"})
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error {
		for _, k := range keys {
			var p map[string]json.RawMessage
			if err := tx.GetJSON(k, &p); err != nil {
				return err
			}
			var c []string
			if err := json.Unmarshal(p["c"], &c); err != nil {
				return err
			}
			var hour int64
			if err := json.Unmarshal(p["h"], &hour); err != nil {
				return err
			}
			assert.Equal(t, fmt.Sprintf("%s%016x:%s", aiUsageHourPrefix, uint64(hour), usageDigest(c[:8]...)), k,
				"the key an older version gave the combination")
			p["c"], _ = json.Marshal(c[:8])
			v, _ := json.Marshal(p)
			if err := tx.PutWithTTL(k, v, DefaultAIUsageRetention); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, st.Close())

	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	assert.Equal(t, 1, hook.count(countedLine), "the records are not counted again")
	groups, err := us.Summary(since, "on_behalf_account,on_behalf_user")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"|": old}, runsByKey(groups))
	assertOnBehalfMatchesTheWalk(t, us, since)

	// New records in the same hours, with and without a claim.
	for i := 0; i < old; i++ {
		require.NoError(t, us.PutRecord(onBehalfRecord(at(i), "", "")))
	}
	assert.ElementsMatch(t, keys, hourKeys(), "no second value for a combination already stored")
	require.NoError(t, us.PutRecord(onBehalfRecord(at(20), "acct", "user")))
	groups, err = us.Summary(since, "on_behalf_account,on_behalf_user")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"|": 2 * old, "acct|user": 1}, runsByKey(groups))
	assertOnBehalfMatchesTheWalk(t, us, since)

	// The version before reads a value of this one: it drops the last two.
	var older struct {
		Combo [8]string `json:"c"`
	}
	v, err := json.Marshal(persistedHour{Combo: comboOf(onBehalfRecord(now, "acct", "user")).fields()})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(v, &older))
	assert.Equal(t, "assistant", older.Combo[3])
}

// A store whose records were never counted (before v0.41.0) is counted
// with the fields of its records.
func TestAIUsageOnBehalfInTheCountOfAnOlderStore(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	var recs []usage.Record
	for i := 0; i < 50; i++ {
		r := onBehalfRecord(now.Add(-time.Duration(i*7+1)*time.Minute), "acct", "user")
		if i%2 == 0 {
			r.OnBehalfAccount, r.OnBehalfUser = "", ""
		}
		recs = append(recs, r)
	}
	writeOldRecords(t, dir, recs, DefaultAIUsageRetention)
	us := openUsageStore(t, dir, 0, &messageHook{})
	defer us.Close()
	groups, err := us.Summary(now.Add(-48*time.Hour), AIUsageGroupOnBehalfUser)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"": 25, "user": 25}, runsByKey(groups))
	assertOnBehalfMatchesTheWalk(t, us, now.Add(-48*time.Hour))
}

// The host's own gateway writes what its key holders claim into records
// of no sender, which no sender's share bounds. A key holder that names a
// new user in every call fills its identity's share of the index and no
// more; past it only the claim is counted as other, and every other field,
// the claims of other identities included, stays exact.
func TestAIUsageOnBehalfClaimsAreBounded(t *testing.T) {
	const limit = 1 << 20
	dir := t.TempDir() + "/ai_usage.db"
	us, err := newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	// One whole hour, two hours ago: all of it comes from the index.
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	const n = 2000
	for i := 0; i < n; i++ {
		r := onBehalfRecord(hour.Add(time.Duration(i)*time.Second), "acct", fmt.Sprintf("made-up-%d", i))
		if i%2 == 1 {
			r.OnBehalfUser = usageOverflow // a claim of the overflow's own name evades nothing
			r.OnBehalfAccount = fmt.Sprintf("made-up-%d", i)
		}
		require.NoError(t, us.PutRecord(r))
	}
	honest := onBehalfRecord(hour.Add(time.Minute), "acct", "someone")
	honest.UserID = "another-assistant"
	require.NoError(t, us.PutRecord(honest))
	check := func(us *AIUsageStore) {
		t.Helper()
		_, size := indexHeld(us)
		assert.LessOrEqual(t, size, int64(limit/usageSenderShares+limit/8), "one share, and the strings' own cost")
		groups, err := us.Summary(hour, "identity,alias,model,account,instance")
		require.NoError(t, err)
		assert.Equal(t, map[string]int64{
			"assistant|sonnet|m|home|" + gateway.UsageInstance + "@hub":         n,
			"another-assistant|sonnet|m|home|" + gateway.UsageInstance + "@hub": 1,
		}, runsByKey(groups), "no other field is moved")
		groups, err = us.Summary(hour, "identity,on_behalf_account,on_behalf_user")
		require.NoError(t, err)
		runs := runsByKey(groups)
		assert.Positive(t, runs["assistant|"+usageOverflow+"|"+usageOverflow])
		assert.EqualValues(t, 1, runs["another-assistant|acct|someone"])
		var total int64
		for _, r := range runs {
			total += r
		}
		assert.EqualValues(t, n+1, total, "the totals add up")
	}
	check(us)
	require.NoError(t, us.Close())
	us, err = newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	check(us)
}

func TestParseAIUsageGroupsOnBehalf(t *testing.T) {
	fields, err := ParseAIUsageGroups("on_behalf_account,day,on_behalf_user")
	require.NoError(t, err)
	assert.Equal(t, []string{"on_behalf_account", "day", "on_behalf_user"}, fields)
	_, err = ParseAIUsageGroups("on_behalf_user,on_behalf_user")
	require.ErrorIs(t, err, errAIUsageGroup)
	for _, f := range aiUsageGroupFields {
		assert.Contains(t, err.Error(), f, "the error names every field")
		assert.Contains(t, aiUsageGroupValue, f)
	}
	assert.Len(t, aiUsageGroupValue, len(aiUsageGroupFields))
}

// A gateway in a process of its own sends the records of all its callers
// under one key. Each caller has a share of the index of its own for whom it
// names, as at a gateway in the admin server's process, and what the gateway
// itself writes takes no sender's share: a caller that names a new user in
// every call moves its own claims past its share to other, and no field of
// another caller, one that comes later included.
func TestACallerOfAGatewayApartFillsItsOwnShareAlone(t *testing.T) {
	const limit = 1 << 20
	dir := t.TempDir() + "/ai_usage.db"
	key := testSenderKey(t)
	us, err := newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	us.now = func() time.Time { return hour.Add(time.Hour) }
	put := func(r usage.Record) {
		t.Helper()
		// Past the rate, which bounds a sender's haste and not its variety.
		us.gate = newCollectGate(usageCollectLimits)
		_, _, reason, err := us.collectFrom("home", key, usage.UsageSubjectFor(gateway.UsageInstance, key), usageJSON(t, r), true)
		require.NoError(t, err)
		require.Empty(t, reason)
	}
	const n, callers = 2000, 5
	for i := range n {
		put(onBehalfRecord(hour.Add(time.Duration(i)*time.Second), "acct", fmt.Sprintf("made-up-%d", i)))
	}
	for i := range callers {
		r := onBehalfRecord(hour.Add(50*time.Minute), "acct", "someone")
		r.UserID, r.AccountID, r.Alias = fmt.Sprintf("caller-%d", i), fmt.Sprintf("tenant-%d", i), fmt.Sprintf("alias-%d", i)
		put(r)
		r = onBehalfRecord(hour.Add(51*time.Minute), "", "")
		r.UserID, r.AccountID, r.Model = fmt.Sprintf("caller-%d", i), fmt.Sprintf("tenant-%d", i), fmt.Sprintf("model-%d", i)
		put(r)
	}
	check := func(us *AIUsageStore) {
		t.Helper()
		_, size := indexHeld(us)
		assert.LessOrEqual(t, size, int64(limit/usageSenderShares+limit/8), "one share, and the strings' own cost")
		groups, err := us.Summary(hour, "identity,account,alias,model,sender")
		require.NoError(t, err)
		want := map[string]int64{"assistant|home|sonnet|m|" + key: n}
		for i := range callers {
			want[fmt.Sprintf("caller-%d|tenant-%d|alias-%d|m|%s", i, i, i, key)] = 1
			want[fmt.Sprintf("caller-%d|tenant-%d|sonnet|model-%d|%s", i, i, i, key)] = 1
		}
		assert.Equal(t, want, runsByKey(groups), "no field but the claims is moved")
		groups, err = us.Summary(hour, "identity,on_behalf_account,on_behalf_user")
		require.NoError(t, err)
		runs := runsByKey(groups)
		assert.Positive(t, runs["assistant|"+usageOverflow+"|"+usageOverflow])
		for i := range callers {
			assert.EqualValues(t, 1, runs[fmt.Sprintf("caller-%d|acct|someone", i)])
		}
		for i := range callers {
			count, err := us.CountRuns(AIRunQuery{AccountID: fmt.Sprintf("tenant-%d", i)})
			require.NoError(t, err)
			assert.Equal(t, 2, count)
		}
	}
	check(us)
	require.NoError(t, us.Close())
	us, err = newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	check(us)
}

// An index with no room left counts whatever comes under other, whoever
// sent it, and ends at that.
func TestAFullIndexCountsAGatewaysRecordsUnderOther(t *testing.T) {
	us, err := newAIUsageStore(t.TempDir()+"/ai_usage.db", 0, nil, 1)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	key, hour := testSenderKey(t), time.Now().UTC().Truncate(time.Hour).Add(-2*time.Hour)
	// The first finds the index empty.
	for i, named := range []string{"", "someone", ""} {
		r := onBehalfRecord(hour.Add(time.Duration(i)*time.Minute), "", named)
		r.UserID = fmt.Sprintf("caller-%d", i)
		_, _, reason, err := us.collectFrom("home", key, usage.UsageSubjectFor(gateway.UsageInstance, key), usageJSON(t, r), true)
		require.NoError(t, err)
		require.Empty(t, reason)
	}
	groups, err := us.Summary(hour, "identity,sender,on_behalf_user")
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"caller-0|" + key + "|": 1, usageOverflow + "|" + usageOverflow + "|" + usageOverflow: 2}, runsByKey(groups))
}

// The share of a caller for whom it names shrinks as the index fills, so
// that callers who each name a new user in every call leave a quarter of
// it, however many they are and whether they come one after the other or
// together. Whoever names nobody, another process that reports under its
// own key included, is still counted as itself, no field but the claims is
// moved, and the totals add up.
func TestNoNumberOfCallersFillsTheUsageIndex(t *testing.T) {
	const limit, callers, each = 512 << 10, 16, 200
	for _, together := range []bool{false, true} {
		t.Run(fmt.Sprintf("together=%v", together), func(t *testing.T) {
			dir := t.TempDir() + "/ai_usage.db"
			us, err := newAIUsageStore(dir, 0, nil, limit)
			require.NoError(t, err)
			waitForRunCounts(t, us)
			hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
			us.now = func() time.Time { return hour.Add(time.Hour) }
			put := func(recs []usage.Record) {
				t.Helper()
				us.mu.Lock()
				defer us.mu.Unlock()
				for _, err := range us.storeRecords(recs) {
					require.NoError(t, err)
				}
			}
			var batch []usage.Record
			for i := range callers * each {
				caller := i / each
				if together {
					caller = i % callers
				}
				r := onBehalfRecord(hour.Add(time.Duration(i)*500*time.Millisecond), "acct", fmt.Sprintf("made-up-%d", i))
				r.UserID = fmt.Sprintf("caller-%02d", caller)
				if batch = append(batch, r); len(batch) == each {
					put(batch)
					batch = batch[:0]
				}
			}

			// Two that come once the callers are done, and name nobody.
			quiet := onBehalfRecord(hour.Add(50*time.Minute), "", "")
			quiet.UserID, quiet.Alias, quiet.Model = "quiet", "new-alias", "new-model"
			put([]usage.Record{quiet})
			key := testSenderKey(t)
			apart := aiTestRecord(hour.Add(51*time.Minute), "agent", "elsewhere", "acct", "m", 1, "")
			require.NoError(t, us.handleAIUsageMessage("agents", usage.UsageSubjectFor("agent", key), usageJSON(t, apart)))

			check := func(us *AIUsageStore) {
				t.Helper()
				_, size := indexHeld(us)
				assert.LessOrEqual(t, size, int64(limit-limit/4+(16<<10)), "three quarters, and what names nobody")
				groups, err := us.Summary(hour, "identity,alias,model,sender")
				require.NoError(t, err)
				want := map[string]int64{"quiet|new-alias|new-model|": 1, "agents/" + key + "/||m|" + key: 1}
				for i := range callers {
					want[fmt.Sprintf("caller-%02d|sonnet|m|", i)] = each
				}
				assert.Equal(t, want, runsByKey(groups), "no field but the claims is moved")

				groups, err = us.Summary(hour, "identity,on_behalf_user")
				require.NoError(t, err)
				var total int64
				kept := map[string]int{}
				for _, g := range groups {
					total += g.Totals.Runs
					if u := g.Values["on_behalf_user"]; u != "" && u != usageOverflow {
						kept[g.Values["identity"]]++
					}
				}
				assert.EqualValues(t, callers*each+2, total, "the totals add up")
				t.Logf("the index holds %d of %d bytes as estimated; users kept of each caller: %v", size, limit, kept)
				if together {
					for i := range callers {
						assert.Greater(t, kept[fmt.Sprintf("caller-%02d", i)], 20, "callers at one time have like shares")
					}
					return
				}
				for i := range 3 {
					assert.Equal(t, kept["caller-00"], kept[fmt.Sprintf("caller-%02d", i)], "a whole share while the index is half empty")
				}
				for i := 3; i < 8; i++ {
					was, is := kept[fmt.Sprintf("caller-%02d", i-1)], kept[fmt.Sprintf("caller-%02d", i)]
					assert.Less(t, is, was, "caller %d has less than the one before", i)
					assert.Greater(t, is, 10, "caller %d has a share", i)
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

// An index that holds more than the callers may fill, as one written
// before their share shrank can, is opened as it is: the names it has
// stay, a new one counts as other in its two values alone, and whoever
// names nobody is still counted as itself.
func TestAnIndexFullerThanCallersMayFillTakesNoNewClaim(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := newAIUsageStore(dir, 0, nil, 1<<20)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	hour := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	const n = 200
	for i := range n {
		require.NoError(t, us.PutRecord(onBehalfRecord(hour.Add(time.Duration(i)*time.Second), "acct", fmt.Sprintf("user-%d", i))))
	}
	_, held := indexHeld(us)
	require.NoError(t, us.Close())

	// The same store with a bound of which that is five sixths.
	limit := held * 6 / 5
	us, err = newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	known := onBehalfRecord(hour.Add(50*time.Minute), "acct", "user-0")
	require.NoError(t, us.PutRecord(known))
	named := onBehalfRecord(hour.Add(51*time.Minute), "acct", "someone")
	named.UserID = "late"
	require.NoError(t, us.PutRecord(named))
	quiet := onBehalfRecord(hour.Add(52*time.Minute), "", "")
	quiet.UserID, quiet.Model = "quiet", "new-model"
	require.NoError(t, us.PutRecord(quiet))

	groups, err := us.Summary(hour, "identity,model,on_behalf_user")
	require.NoError(t, err)
	want := map[string]int64{"assistant|m|user-0": 2, "late|m|" + usageOverflow: 1, "quiet|new-model|": 1}
	for i := 1; i < n; i++ {
		want[fmt.Sprintf("assistant|m|user-%d", i)] = 1
	}
	assert.Equal(t, want, runsByKey(groups))
}
