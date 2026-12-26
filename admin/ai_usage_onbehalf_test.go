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
