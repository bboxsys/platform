package admin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logSenderFixture is the log collector of an account on an operator-mode
// server, and a service without a publish list, connected as a service
// session connects it.
type logSenderFixture struct {
	*vaultFixture
	ls    *LogStore
	loose *user.Service
	nc    *nats.Conn
}

func newLogSenderFixture(t *testing.T) *logSenderFixture {
	t.Helper()
	f := &logSenderFixture{vaultFixture: newVaultFixture(t)}
	require.NoError(t, f.as.InitLogStoreWithOptions(t.TempDir()+"/logs.db", LogStoreOptions{}))
	f.ls = f.as.LogStore()
	hub := startOperatorHub(t, f.as)
	connect := func(service string) *nats.Conn {
		s, err := f.as.NewServiceSessionByID(f.adminAccount, service)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		c := s.Credentials()
		nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(c.JWT, c.Seed))
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	collector := connect(collectorService)
	require.NoError(t, subscribeLogs(collector, f.adminAccount, f.ls))
	require.NoError(t, collector.Flush())
	f.nc = connect("loose")
	f.loose = serviceNamed(t, f.vaultFixture, "loose")
	require.Nil(t, f.loose.Permissions)
	return f
}

// serviceNamed is the service of the admin account with the name, made when
// there is none.
func serviceNamed(t *testing.T, f *vaultFixture, name string) *user.Service {
	t.Helper()
	return (&usageSenderFixture{vaultFixture: f}).service(t, name)
}

func (f *logSenderFixture) agent(t *testing.T, name string) *user.Agent {
	t.Helper()
	a, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: name, HostID: name, Hostname: name})
	require.NoError(t, err)
	return a
}

// send publishes on the loose service's connection and answers what the
// collector made of it: the reason of the drop, or "taken" once it is stored.
func (f *logSenderFixture) send(t *testing.T, m *nats.Msg) string {
	t.Helper()
	dropped := func() map[string]int {
		f.ls.gate.mu.Lock()
		defer f.ls.gate.mu.Unlock()
		out := map[string]int{}
		for _, d := range f.ls.gate.drops {
			for reason, n := range d.reasons {
				out[reason] += n
			}
		}
		return out
	}
	drops, answer := dropped(), ""
	stored, _ := f.ls.Size()
	require.NoError(t, f.nc.PublishMsg(m))
	require.Eventually(t, func() bool {
		for reason, n := range dropped() {
			if n > drops[reason] {
				answer = reason
			}
		}
		if now, _ := f.ls.Size(); answer == "" && now > stored {
			answer = "taken"
		}
		return answer != ""
	}, 5*time.Second, 5*time.Millisecond, "the line changed nothing")
	return answer
}

func logLine(t *testing.T, message string) []byte {
	t.Helper()
	return entryJSON(t, &logentry.LogEntry{Service: "worker", Level: "info", Message: message})
}

// senders are the lines the store holds, by the sender they stand under.
func (f *logSenderFixture) senders(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, e := range allEntries(t, f.ls) {
		out[e.Sender]++
	}
	return out
}

// TestAServiceLogsUnderItsOwnKeyAlone: a service without a publish list may
// publish on every subject of its account. Its own lines are taken; one under
// the key of another service or an agent that signs is dropped with the
// reason sender, signed by the service or not signed at all, and costs the
// other identity nothing of its rate.
func TestAServiceLogsUnderItsOwnKeyAlone(t *testing.T) {
	f := newLogSenderFixture(t)
	other, agent := serviceNamed(t, f.vaultFixture, "knowledge_server"), f.agent(t, "worker")
	own := logentry.NATSSubjectFor("worker", f.loose.PublicKey)
	assert.Equal(t, "taken", f.send(t, signedBy(t, f.loose.Seed, own, logLine(t, "own"))))

	for name, id := range map[string]*user.UserBase{"another service": &other.UserBase, "an agent": &agent.UserBase} {
		subject := logentry.NATSSubjectFor("worker", id.PublicKey)
		assert.Equal(t, dropSender, f.send(t, signedBy(t, f.loose.Seed, subject, logLine(t, "forged"))), "signed by the service under the key of %s", name)
		assert.Equal(t, "taken", f.send(t, signedBy(t, id.Seed, subject, logLine(t, "its own"))), name)
		took := func() float64 {
			f.ls.gate.mu.Lock()
			defer f.ls.gate.mu.Unlock()
			return f.ls.gate.senders[gateSender{f.adminAccount, id.PublicKey}].tokens
		}
		before := took()
		assert.Equal(t, dropSender, f.send(t, unsigned(subject, logLine(t, "forged"))), "without a signature under the key of %s", name)
		// A signature is good for its subject and its data alone.
		moved := signedBy(t, id.Seed, logentry.NATSSubjectFor("other", id.PublicKey), logLine(t, "its own"))
		moved.Subject = subject
		assert.Equal(t, dropSender, f.send(t, moved), "the signature of %s on another subject", name)
		changed := signedBy(t, id.Seed, subject, logLine(t, "its own"))
		changed.Data = logLine(t, "forged")
		assert.Equal(t, dropSender, f.send(t, changed), "the signature of %s on other data", name)
		assert.GreaterOrEqual(t, took(), before, "a forged line took of the rate of %s", name)
	}
	assert.Equal(t, map[string]int{f.loose.PublicKey: 1, other.PublicKey: 1, agent.PublicKey: 1}, f.senders(t))
}

// TestLinesOfAVersionThatDoesNotSignAreCollected: the lines of an agent or a
// service whose version does not sign go on being collected, also while it
// signs its usage, and so is the line of a key nobody on record has, which
// leaves nothing behind. Once an identity has signed a line, one under its key
// without a signature is dropped.
func TestLinesOfAVersionThatDoesNotSignAreCollected(t *testing.T) {
	f := newLogSenderFixture(t)
	require.NoError(t, f.as.InitAIUsageStore(t.TempDir()+"/ai_usage.db", 0))
	service, agent := serviceNamed(t, f.vaultFixture, "earlier"), f.agent(t, "worker")
	for name, id := range map[string]*user.UserBase{"a service": &service.UserBase, "an agent": &agent.UserBase} {
		subject := logentry.NATSSubjectFor("worker", id.PublicKey)
		usage := signedBy(t, id.Seed, "sys.ai.heartbeat.worker."+id.PublicKey, []byte("{}"))
		require.True(t, f.as.aiUsageStore.senderProved(f.adminAccount, id.PublicKey, usage))
		for range 3 {
			assert.Equal(t, "taken", f.send(t, unsigned(subject, logLine(t, "as before"))), name)
		}
		assert.Equal(t, "taken", f.send(t, signedBy(t, id.Seed, subject, logLine(t, "signed"))), name)
		assert.Equal(t, dropSender, f.send(t, unsigned(subject, logLine(t, "no longer"))), name)
	}
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := kp.Seed()
	require.NoError(t, err)
	nobody, err := kp.PublicKey()
	require.NoError(t, err)
	subject := logentry.NATSSubjectFor("worker", nobody)
	assert.Equal(t, "taken", f.send(t, signedBy(t, string(seed), subject, logLine(t, "nobody's"))))
	assert.Equal(t, "taken", f.send(t, unsigned(subject, logLine(t, "nobody's"))))
	f.ls.signingMu.Lock()
	defer f.ls.signingMu.Unlock()
	assert.Len(t, f.ls.signing, 2, "what is remembered is bounded by the identities on record")
}

// TestAFloodOfForgedLinesIsBounded: signatures that prove nothing are checked
// at most 500 times a second under one key and 1,000 in an account, those of a
// sender over its own rate not at all, and the lines of the others are taken
// meanwhile.
func TestAFloodOfForgedLinesIsBounded(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	identity := func() (seed, key string) {
		kp, err := nkeys.CreateUser()
		require.NoError(t, err)
		s, err := kp.Seed()
		require.NoError(t, err)
		key, err = kp.PublicKey()
		require.NoError(t, err)
		return string(s), key
	}
	ls.senders = everybody{}
	collect := func(seed, key string) string {
		return dropReason(ls.collectMsg("ACCT", signedBy(t, seed, logentry.NATSSubjectFor("worker", key), logLine(t, "x"))))
	}
	forger, forgers := identity()
	named, namedKey := identity()
	other, otherKey := identity()
	count := func(n int, f func(i int) string) map[string]int {
		out := map[string]int{}
		for i := range n {
			out[f(i)]++
		}
		return out
	}
	assert.Equal(t, map[string]int{dropSender: 500, dropRate: 100}, count(600, func(int) string { return collect(forger, namedKey) }))
	assert.Equal(t, "", collect(other, otherKey), "another sender's line")
	assert.Equal(t, dropRate, collect(named, namedKey), "nothing under the key is read while the flood lasts")
	assert.Equal(t, map[string]int{dropSender: 500, dropRate: 100}, count(600, func(i int) string {
		_, key := identity()
		return collect(forger, key)
	}), "under keys made up for it, up to the account's bound")
	clock.add(time.Second)
	assert.Equal(t, "", collect(named, namedKey))

	clock.add(time.Minute)
	assert.Equal(t, map[string]int{"": 300, dropRate: 50}, count(350, func(int) string { return collect(forger, forgers) }))
	assert.Equal(t, dropRate, collect(other, forgers), "over the sender's own rate no signature is checked")
}

// TestLookUpsOfUnknownSignersAreBounded: whose key it is is asked for a signed
// line of a key that no identity has as often as a failed check is allowed.
func TestLookUpsOfUnknownSignersAreBounded(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	clock := &fakeClock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	ls.now = clock.now
	asked := 0
	ls.senders = nobodyKnown{&asked}
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := kp.Seed()
	require.NoError(t, err)
	key, err := kp.PublicKey()
	require.NoError(t, err)
	line := signedBy(t, string(seed), logentry.NATSSubjectFor("worker", key), logLine(t, "x"))
	for range 600 {
		_ = ls.collectMsg("ACCT", line)
	}
	assert.Equal(t, 500, asked)
}

// TestBothLogStoresKnowTheIdentities: a log store asks the admin's Store whose
// a key is, whichever way the host opens it. Without, no identity would be
// remembered to sign its lines.
func TestBothLogStoresKnowTheIdentities(t *testing.T) {
	for name, open := range map[string]func(*AdminServer, string) error{
		"InitLogStore":            func(as *AdminServer, dir string) error { return as.InitLogStore(dir, 10) },
		"InitLogStoreWithOptions": func(as *AdminServer, dir string) error { return as.InitLogStoreWithOptions(dir, LogStoreOptions{}) },
	} {
		as := newTestAdminServer(t, t.TempDir()+"/admin.db")
		require.NoError(t, open(as, t.TempDir()+"/logs.db"), name)
		assert.True(t, as.LogStore().senders == identityLookup(as.st), name)
	}
}

// nobodyKnown is an identityLookup that knows no key and counts the questions.
type nobodyKnown struct{ asked *int }

func (n nobodyKnown) hasIdentity(string, string, ...string) (bool, error) {
	*n.asked++
	return false, nil
}

// everybody is an identityLookup that knows every key.
type everybody struct{}

func (everybody) hasIdentity(string, string, ...string) (bool, error) { return true, nil }

// BenchmarkLogLine is what a signature costs a log line: made by the logger's
// client, and checked by the collector, beside the store of the line.
func BenchmarkLogLine(b *testing.B) {
	kp, err := nkeys.CreateUser()
	require.NoError(b, err)
	seed, err := kp.Seed()
	require.NoError(b, err)
	key, err := kp.PublicKey()
	require.NoError(b, err)
	subject := logentry.NATSSubjectFor("worker", key)
	for _, size := range []int{500, 16000} {
		data, err := json.Marshal(logentry.NewLogEntryWithFields("worker", "info", "http request", "worker", map[string]interface{}{"path": strings.Repeat("a", size-330)}))
		require.NoError(b, err)
		bare := unsigned(subject, data)
		signed, err := messenger.SenderMsg(string(seed), subject, data)
		require.NoError(b, err)
		b.Run(fmt.Sprintf("sign/%d", len(data)), func(b *testing.B) {
			for b.Loop() {
				_, _ = messenger.SenderMsg(string(seed), subject, data)
			}
		})
		for name, m := range map[string]*nats.Msg{"collect unsigned": bare, "collect signed": signed} {
			b.Run(fmt.Sprintf("%s/%d", name, len(data)), func(b *testing.B) {
				ls, err := NewLogStoreWithOptions(b.TempDir(), LogStoreOptions{}, logger.NewLogger("test", "log_store"))
				require.NoError(b, err)
				defer ls.Close()
				ls.gate.limits = collectLimits{1e12, 1e12, 1e12, 1e12}
				for b.Loop() {
					if err := ls.collectMsg("ACCT", m); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
