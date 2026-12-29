package admin

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSenderKey is the public key of a user identity made for the test.
func testSenderKey(t *testing.T) string {
	t.Helper()
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	pk, err := kp.PublicKey()
	require.NoError(t, err)
	return pk
}

// fakeClock is a clock a test moves by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func entryJSON(t *testing.T, e *logentry.LogEntry) []byte {
	t.Helper()
	b, err := json.Marshal(e)
	require.NoError(t, err)
	return b
}

func allEntries(t *testing.T, ls *LogStore) []logentry.LogEntry {
	t.Helper()
	all, _, err := ls.GetLogEntries(&LogQuery{SortDir: "asc"})
	require.NoError(t, err)
	return all
}

func dropReason(err error) string {
	if d, ok := err.(*collectDrop); ok {
		return d.reason
	}
	return ""
}

func TestCollectRefusesAServiceTheSubjectDoesNotName(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	key := testSenderKey(t)
	e := &logentry.LogEntry{Service: "admin_server", Level: "info", Message: "login: success"}

	for _, subject := range []string{
		"sys.log.agent." + key,               // another service than the entry's
		"sys.log.agent",                      // the same, on the legacy subject
		"sys.log.admin_server",               // the legacy subject, refused since v0.40.0
		"sys.log.admin_server.not-a-key",     // a last token that is no user key
		"sys.log.admin_server." + key + ".x", // a token too many
		"sys.log",                            // no service
		"sys.log.admin_server." + strings.Replace(key, "U", "A", 1),
		"sys.metrics.admin_server." + key,
	} {
		err := ls.Collect("ACCT", subject, entryJSON(t, e))
		assert.Equal(t, dropSubject, dropReason(err), "subject %s", subject)
	}
	assert.Empty(t, allEntries(t, ls))

	require.NoError(t, ls.Collect("ACCT", "sys.log.admin_server."+key, entryJSON(t, e)))
	got := allEntries(t, ls)
	require.Len(t, got, 1)
	assert.Equal(t, key, got[0].Sender)
}

func TestCollectStampsTheEntry(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	key := testSenderKey(t)

	require.NoError(t, ls.Collect("ADMIN", "sys.log.admin_server."+key, entryJSON(t, &logentry.LogEntry{Service: "admin_server", Message: "first"})))
	first := allEntries(t, ls)[0]

	// A publisher's id, time, account, sender and truncation are its claim.
	forged := &logentry.LogEntry{
		ID: first.ID, Timestamp: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(),
		Service: "admin_server", Level: "info", Message: "rewritten", Hostname: "hub-0", Component: "c",
		Account: "OTHER", Sender: "UOTHER", Truncated: true, Fields: map[string]interface{}{"k": "v"},
	}
	clock.add(time.Millisecond)
	require.NoError(t, ls.Collect("TENANT", "sys.log.admin_server."+key, entryJSON(t, forged)))
	got := allEntries(t, ls)
	require.Len(t, got, 2, "an entry under an existing id adds an entry")
	assert.Equal(t, "first", got[0].Message, "the original is left as it was")
	assert.Equal(t, first, got[0])
	e := got[1]
	assert.NotEqual(t, first.ID, e.ID)
	_, ok := canonicalLogID(e.ID)
	assert.True(t, ok)
	assert.Equal(t, clock.now().UnixMilli(), e.Timestamp)
	assert.Equal(t, "TENANT", e.Account)
	assert.Equal(t, key, e.Sender)
	assert.False(t, e.Truncated)
	assert.Equal(t, "hub-0", e.Hostname, "the host, level, component and fields are kept as sent")
	assert.Equal(t, "info", e.Level)
	assert.Equal(t, "c", e.Component)
	assert.Equal(t, "v", e.Fields["k"])

	// Ids made in the same millisecond keep their order.
	for i := 0; i < 50; i++ {
		require.NoError(t, ls.Collect("ADMIN", "sys.log.admin_server."+key, entryJSON(t, &logentry.LogEntry{Service: "admin_server", Message: fmt.Sprint(i)})))
	}
	got = allEntries(t, ls)
	for i := 0; i < 50; i++ {
		assert.Equal(t, fmt.Sprint(i), got[2+i].Message)
	}
}

func TestCollectCutsAnEntryToTheCap(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	key := testSenderKey(t)
	subject := "sys.log.svc." + key

	// Control characters become U+FFFD; tab and newline stay.
	require.NoError(t, ls.Collect("A", subject, entryJSON(t, &logentry.LogEntry{
		Service: "svc", Message: "a\x1b[31mb\tc\nd\x7f", Fields: map[string]interface{}{"f": "x\x00y", "n": map[string]interface{}{"m": "\r"}},
	})))
	small := allEntries(t, ls)[0]
	assert.Equal(t, "a�[31mb\tc\nd�", small.Message)
	assert.Equal(t, "x�y", small.Fields["f"])
	assert.Equal(t, map[string]interface{}{"m": "�"}, small.Fields["n"])
	assert.False(t, small.Truncated)

	// Over the cap: the message to 4,096 bytes and each string to 1,024,
	// at UTF-8 boundaries, then the largest fields dropped.
	fields := map[string]interface{}{"small": "kept", "number": 7}
	for i := 0; i < 40; i++ {
		fields[fmt.Sprintf("f%02d", i)] = strings.Repeat("é", 2000)
	}
	fields["nested"] = map[string]interface{}{"deep": strings.Repeat("n", 50000)}
	big := &logentry.LogEntry{Service: "svc", Level: "info", Message: strings.Repeat("ü", 300000), Hostname: strings.Repeat("h", 5000), Fields: fields}
	data := entryJSON(t, big)
	require.Less(t, len(data), maxCollectedLogBytes)
	require.NoError(t, ls.Collect("A", subject, data))
	got := allEntries(t, ls)
	require.Len(t, got, 2)
	e := got[1]
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(raw), logentry.MaxEntryBytes)
	assert.True(t, e.Truncated)
	assert.LessOrEqual(t, len(e.Message), logMessageCut)
	assert.Greater(t, len(e.Message), logMessageCut-2)
	assert.True(t, utf8.ValidString(e.Message))
	assert.Len(t, e.Hostname, logFieldCut)
	assert.Equal(t, "kept", e.Fields["small"], "the small fields stay")
	assert.EqualValues(t, 7, e.Fields["number"])
	assert.NotContains(t, e.Fields, "nested", "the largest field goes first")
	for k, v := range e.Fields {
		if s, ok := v.(string); ok {
			assert.LessOrEqual(t, len(s), logFieldCut, k)
			assert.True(t, utf8.ValidString(s), k)
		}
	}

	// More than 1 MiB is dropped; so is what does not decode.
	huge := &logentry.LogEntry{Service: "svc", Message: strings.Repeat("a", maxCollectedLogBytes)}
	assert.Equal(t, dropSize, dropReason(ls.Collect("A", subject, entryJSON(t, huge))))
	assert.Equal(t, dropDecode, dropReason(ls.Collect("A", subject, []byte("{"))))
	assert.Len(t, allEntries(t, ls), 2)
}

func TestCollectLimitsTheRate(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	a, b := testSenderKey(t), testSenderKey(t)
	send := func(account, key string, n int) (ok, rate int) {
		for i := 0; i < n; i++ {
			err := ls.Collect(account, "sys.log.svc."+key, entryJSON(t, &logentry.LogEntry{Service: "svc"}))
			switch {
			case err == nil:
				ok++
			case dropReason(err) == dropRate:
				rate++
			default:
				t.Fatalf("unexpected error %v", err)
			}
		}
		return ok, rate
	}

	ok, rate := send("ACCT", a, 400)
	assert.Equal(t, 300, ok, "a burst of 300 per sender")
	assert.Equal(t, 100, rate)
	ok, _ = send("ACCT", b, 10)
	assert.Equal(t, 10, ok, "another sender has its own bucket")
	clock.add(time.Second)
	ok, rate = send("ACCT", a, 150)
	assert.Equal(t, 100, ok, "100 a second after the burst")
	assert.Equal(t, 50, rate)

	// Per account: 1,000, whatever the senders.
	clock.add(10 * time.Second)
	total := 0
	for i := 0; i < 6; i++ {
		ok, _ := send("BUSY", testSenderKey(t), 300)
		total += ok
	}
	assert.Equal(t, 1000, total)
}

func TestCollectStoresInArrivalOrder(t *testing.T) {
	// logstore -mode pin, as a test: entries whose ids sort after every
	// ULID no longer outlive the services' entries.
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{MaxEntries: 100})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	svc, agent := testSenderKey(t), testSenderKey(t)
	put := func(key, msg string, n int, id string) {
		for i := 0; i < n; i++ {
			clock.add(10 * time.Millisecond)
			e := &logentry.LogEntry{Service: "admin_server", Message: fmt.Sprintf("%s %04d", msg, i)}
			if id != "" {
				e.ID = fmt.Sprintf("%s-%04d", id, i)
				e.Timestamp = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
			}
			require.NoError(t, ls.Collect("ADMIN", "sys.log.admin_server."+key, entryJSON(t, e)))
		}
		ls.pruneWG.Wait() // the prunes the writes asked for
		require.NoError(t, ls.Prune())
	}
	// count answers the entries of the services and the publisher's
	// indices, in key order.
	count := func() (services int, forged []int) {
		for _, e := range allEntries(t, ls) {
			var i int
			if _, err := fmt.Sscanf(e.Message, "service %d", &i); err == nil {
				services++
				continue
			}
			_, err := fmt.Sscanf(e.Message, "forged %d", &i)
			require.NoError(t, err)
			forged = append(forged, i)
		}
		return
	}
	// arrivalSuffix reports whether got is the last len(got) of 0..n-1.
	arrivalSuffix := func(got []int, n int) bool {
		for j, i := range got {
			if i != n-len(got)+j {
				return false
			}
		}
		return true
	}
	put(svc, "service", 50, "")
	put(agent, "forged", 100, "zzzz")
	s, f := count()
	assert.Equal(t, 0, s, "the oldest arrivals go first")
	assert.True(t, arrivalSuffix(f, 100), "the publisher's newest arrivals stay: %v", f)
	put(svc, "service", 20, "")
	s, f2 := count()
	assert.Equal(t, 20, s, "every entry of the services after the publisher's is present")
	assert.Less(t, len(f2), len(f))
	assert.True(t, arrivalSuffix(f2, 100), "the publisher's entries are pruned in arrival order: %v", f2)
}

func TestCollectReportsDrops(t *testing.T) {
	logs := &logCapture{}
	l := logger.NewLogger("test", "collect")
	l.AttachPublisher(logs, "admin_server", 0)
	ls, err := NewLogStoreWithOptions(t.TempDir(), LogStoreOptions{}, l)
	require.NoError(t, err)
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	key := testSenderKey(t)
	secret := "a-field-value-that-must-not-be-logged"
	for i := 0; i < 305; i++ {
		_ = ls.Collect("ACCT", "sys.log.svc."+key, entryJSON(t, &logentry.LogEntry{Service: "svc", Message: secret}))
	}
	_ = ls.Collect("ACCT", "sys.log.other."+key, entryJSON(t, &logentry.LogEntry{Service: "svc", Message: secret}))
	_ = ls.Collect("TENANT", "sys.log.svc."+key, []byte("{"+secret))
	ls.gate.report(l, clock.now())

	var lines []map[string]interface{}
	require.Eventually(t, func() bool {
		lines = nil
		for _, s := range strings.Split(logs.all(), "\n") {
			var e logentry.LogEntry
			if json.Unmarshal([]byte(s), &e) == nil && e.Message == "collectors: dropped" {
				lines = append(lines, e.Fields)
			}
		}
		return len(lines) == 2
	}, 2*time.Second, 10*time.Millisecond)
	// The logger publishes each line on a goroutine of its own, in no order.
	if lines[0]["account"] != "ACCT" {
		lines[0], lines[1] = lines[1], lines[0]
	}
	assert.Equal(t, "ACCT", lines[0]["account"])
	assert.Equal(t, key, lines[0]["sender"])
	assert.Equal(t, "log", lines[0]["kind"])
	assert.Equal(t, "rate", lines[0]["reason"])
	assert.EqualValues(t, 6, lines[0]["count"])
	assert.Equal(t, "TENANT", lines[1]["account"])
	assert.Equal(t, "decode", lines[1]["reason"])
	assert.NotContains(t, logs.all(), secret)

	// Nothing new, nothing written.
	before := logs.all()
	ls.gate.report(l, clock.now())
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, before, logs.all())
}

func TestLogReadsFilterAndGroupByAccount(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	key := testSenderKey(t)
	for i, account := range []string{"A", "B", "B"} {
		require.NoError(t, ls.Collect(account, "sys.log.svc."+key, entryJSON(t, &logentry.LogEntry{Service: "svc", Message: fmt.Sprint(i)})))
	}
	got, _, err := ls.GetLogEntries(&LogQuery{Account: "B"})
	require.NoError(t, err)
	assert.Len(t, got, 2)
	n, err := ls.GetLogEntriesCount(&LogQuery{Account: "A"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	buckets, err := ls.GetLogSummary(&LogQuery{}, "account", 0)
	require.NoError(t, err)
	assert.Equal(t, []LogBucket{{Key: "B", Count: 2}, {Key: "A", Count: 1}}, buckets)
}

func TestCollectLogsOverNATS(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	srv := startTestNATS(t)
	require.NoError(t, subscribeLogs(natsConnect(t, srv), "TENANT", ls))
	pub := natsConnect(t, srv)
	key := testSenderKey(t)
	e := &logentry.LogEntry{ID: "zzzz-1", Service: "agent", Message: "hello", Account: "ADMIN"}
	require.NoError(t, pub.Publish(logentry.NATSSubjectFor("agent", key), entryJSON(t, e)))
	require.NoError(t, pub.Publish(logentry.NATSSubjectFor("admin_server", key), entryJSON(t, e)))
	require.NoError(t, pub.Flush())
	require.Eventually(t, func() bool { return len(allEntries(t, ls)) == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	got := allEntries(t, ls)
	require.Len(t, got, 1, "the entry whose service the subject does not name is dropped")
	assert.Equal(t, "TENANT", got[0].Account)
	assert.Equal(t, key, got[0].Sender)
	assert.NotEqual(t, "zzzz-1", got[0].ID)
}

func TestCollectGateMakesNoBucketOverTheAccountRate(t *testing.T) {
	g := newCollectGate(logCollectLimits)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5000; i++ {
		g.allow("ACCT", fmt.Sprintf("sender%d", i), now)
	}
	assert.Equal(t, 1000, len(g.senders), "a sender bucket only while the account has a token")
	g.report(nil, now.Add(time.Minute))
	assert.Empty(t, g.senders, "full buckets are forgotten at the report")
	assert.Empty(t, g.accounts)
}

// TestCollectBoundsTheWork: a message over its sender's rate is
// dropped before it is decoded, and an entry whose fields hold more values
// than maxCollectedLogValues, or nest deeper than maxCollectedLogDepth, is
// dropped rather than cut.
func TestCollectBoundsTheWork(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	key := testSenderKey(t)
	subject := "sys.log.svc." + key

	many := map[string]interface{}{}
	for i := 0; i <= maxCollectedLogValues; i++ {
		many[fmt.Sprint("f", i)] = i
	}
	assert.Equal(t, dropSize, dropReason(ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc", Fields: many}))))
	list := make([]interface{}, maxCollectedLogValues)
	assert.Equal(t, dropSize, dropReason(ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc", Fields: map[string]interface{}{"list": list}}))))
	deep := map[string]interface{}{"leaf": 1}
	for i := 0; i < maxCollectedLogDepth; i++ {
		deep = map[string]interface{}{"x": deep}
	}
	assert.Equal(t, dropSize, dropReason(ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc", Fields: deep}))))

	fits := map[string]interface{}{}
	for i := 0; i < maxCollectedLogValues; i++ {
		fits[fmt.Sprint("f", i)] = i
	}
	require.NoError(t, ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc", Fields: fits})))
	nested := map[string]interface{}{"leaf": 1}
	for i := 0; i < maxCollectedLogDepth-2; i++ {
		nested = map[string]interface{}{"x": nested}
	}
	require.NoError(t, ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc", Fields: nested})))
	assert.Len(t, allEntries(t, ls), 2)

	// Over the rate, a message is not even decoded: what does not parse is
	// counted as over the rate, not as undecodable.
	for i := 0; i < 400; i++ {
		_ = ls.Collect("ACCT", subject, entryJSON(t, &logentry.LogEntry{Service: "svc"}))
	}
	assert.Equal(t, dropRate, dropReason(ls.Collect("ACCT", subject, []byte("{not json"))))
}
