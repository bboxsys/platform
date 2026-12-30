package admin

import (
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usageSenderFixture is the usage collector of an account on an
// operator-mode server, and a service without a publish list, connected as a
// service session connects it.
type usageSenderFixture struct {
	*vaultFixture
	loose *user.Service
	nc    *nats.Conn
}

func newUsageSenderFixture(t *testing.T) *usageSenderFixture {
	t.Helper()
	f := &usageSenderFixture{vaultFixture: newVaultFixture(t)}
	require.NoError(t, f.as.InitAIUsageStore(t.TempDir()+"/ai_usage.db", 0))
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
	require.NoError(t, subscribeAIUsage(collector, f.adminAccount, f.as.aiUsageStore))
	require.NoError(t, collector.Flush())
	f.nc = connect("loose")
	f.loose = f.service(t, "loose")
	require.Nil(t, f.loose.Permissions)
	return f
}

// service is the service of the account with the name, made when there is
// none.
func (f *usageSenderFixture) service(t *testing.T, name string) *user.Service {
	t.Helper()
	services, err := f.as.Store().GetServices(f.adminAccount)
	require.NoError(t, err)
	for i := range *services {
		if s := &(*services)[i]; s.Name == name {
			return s
		}
	}
	s, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.adminAccount, Name: name})
	require.NoError(t, err)
	return s
}

// send publishes on the loose service's connection and answers what the
// collector made of it: the reason of the drop, or "taken" once the store
// has changed.
func (f *usageSenderFixture) send(t *testing.T, m *nats.Msg) string {
	t.Helper()
	us := f.as.aiUsageStore
	dropped := func() map[string]int {
		us.gate.mu.Lock()
		defer us.gate.mu.Unlock()
		out := map[string]int{}
		for _, d := range us.gate.drops {
			for reason, n := range d.reasons {
				out[reason] += n
			}
		}
		return out
	}
	stored := func() string {
		// The rows as they are stored: Instances adds what is in memory.
		rows, err := us.instanceRows()
		require.NoError(t, err)
		return string(usageJSON(t, rows))
	}
	drops, rows, answer := dropped(), stored(), ""
	require.NoError(t, f.nc.PublishMsg(m))
	require.Eventually(t, func() bool {
		for reason, n := range dropped() {
			if n > drops[reason] {
				answer = reason
			}
		}
		if answer == "" && stored() != rows {
			answer = "taken"
		}
		return answer != ""
	}, 5*time.Second, 5*time.Millisecond, "the message changed nothing")
	return answer
}

func signedBy(t *testing.T, seed, subject string, data []byte) *nats.Msg {
	t.Helper()
	m, err := messenger.SenderMsg(seed, subject, data)
	require.NoError(t, err)
	return m
}

func unsigned(subject string, data []byte) *nats.Msg {
	m := nats.NewMsg(subject)
	m.Data = data
	return m
}

// senders are the runs the store holds, by the sender they count under.
func (f *usageSenderFixture) senders(t *testing.T) map[string]int {
	t.Helper()
	runs, _, err := f.as.aiUsageStore.Runs(AIRunQuery{})
	require.NoError(t, err)
	out := map[string]int{}
	for _, r := range runs {
		out[r.Sender]++
	}
	return out
}

// TestAServiceReportsUsageUnderItsOwnKeyAlone: a service without a publish
// list may publish on every subject of its account. Its own records and
// heartbeats are taken; those under another service's key, an agent's, a
// key of nobody, or without a signature are dropped with the reason sender,
// and cost the other identity nothing of its rate.
func TestAServiceReportsUsageUnderItsOwnKeyAlone(t *testing.T) {
	f := newUsageSenderFixture(t)
	other := f.service(t, "gateway_server")
	agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: "worker", HostID: "worker", Hostname: "worker"})
	require.NoError(t, err)
	record := func(host string) []byte {
		return usageJSON(t, aiTestRecord(time.Now(), "worker", host, f.adminAccount, "m", 1, ""))
	}
	beat := func(host string) []byte {
		return usageJSON(t, usage.Heartbeat{Instance: "worker", Host: host, At: time.Now(), IntervalSeconds: 60})
	}
	own := usage.UsageSubjectFor("worker", f.loose.PublicKey)

	for name, key := range map[string]string{"another service": other.PublicKey, "an agent": agent.PublicKey, "nobody": testSenderKey(t)} {
		assert.Equal(t, dropSender, f.send(t, signedBy(t, f.loose.Seed, usage.UsageSubjectFor("worker", key), record("h1"))), "a record under the key of %s", name)
		assert.Equal(t, dropSender, f.send(t, signedBy(t, f.loose.Seed, usage.HeartbeatSubjectFor("worker", key), beat("h1"))), "a heartbeat under the key of %s", name)
	}
	assert.Equal(t, dropSender, f.send(t, unsigned(usage.UsageSubjectFor("worker", other.PublicKey), record("h1"))), "unsigned under a service's key")
	assert.Equal(t, dropSender, f.send(t, unsigned(own, record("h1"))), "unsigned under its own: nothing says whose it is")
	// A signature is good for its subject and its data alone.
	moved := signedBy(t, other.Seed, usage.HeartbeatSubjectFor("worker", other.PublicKey), record("h1"))
	moved.Subject = usage.UsageSubjectFor("worker", other.PublicKey)
	assert.Equal(t, dropSender, f.send(t, moved), "another's signature on another subject")
	changed := signedBy(t, other.Seed, moved.Subject, record("h1"))
	changed.Data = record("h2")
	assert.Equal(t, dropSender, f.send(t, changed), "another's signature on other data")
	assert.Empty(t, f.senders(t))
	us := f.as.aiUsageStore
	us.gate.mu.Lock()
	assert.Empty(t, us.gate.senders, "a dropped message took of a rate")
	us.gate.mu.Unlock()

	assert.Equal(t, "taken", f.send(t, signedBy(t, f.loose.Seed, own, record("h1"))))
	assert.Equal(t, "taken", f.send(t, signedBy(t, f.loose.Seed, usage.HeartbeatSubjectFor("worker", f.loose.PublicKey), beat("h1"))))
	assert.Equal(t, map[string]int{f.loose.PublicKey: 1}, f.senders(t))
}

// TestAnAgentThatDoesNotSignIsCountedUntilItDoes: an agent of an earlier
// version, whose JWT binds its subjects, goes on being counted; once it has
// signed, a message under its key without its signature is dropped.
func TestAnAgentThatDoesNotSignIsCountedUntilItDoes(t *testing.T) {
	f := newUsageSenderFixture(t)
	agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: "worker", HostID: "worker", Hostname: "worker"})
	require.NoError(t, err)
	subject := usage.UsageSubjectFor("worker", agent.PublicKey)
	record := func() []byte {
		return usageJSON(t, aiTestRecord(time.Now(), "worker", "h1", f.adminAccount, "m", 1, ""))
	}
	assert.Equal(t, "taken", f.send(t, unsigned(subject, record())))
	assert.Equal(t, "taken", f.send(t, signedBy(t, agent.Seed, subject, record())))
	assert.Equal(t, dropSender, f.send(t, unsigned(subject, record())))
	assert.Equal(t, map[string]int{agent.PublicKey: 2}, f.senders(t))
}

// unsignedAgents are the public keys UnsignedAgents answers.
func (f *usageSenderFixture) unsignedAgents(t *testing.T) []string {
	t.Helper()
	agents, err := f.as.aiUsageStore.UnsignedAgents()
	require.NoError(t, err)
	keys := []string{}
	for _, a := range agents {
		assert.Equal(t, f.adminAccount, a.AccountID)
		assert.WithinDuration(t, time.Now(), a.LastSeen, time.Minute)
		keys = append(keys, a.PublicKey)
	}
	return keys
}

// TestAHostAsksEveryAgentForASignature: with RequireAgentSignatures the
// first message under an agent's key that the agent has not signed is
// dropped with the reason sender too, a record and a heartbeat, and what the
// agent signs is counted.
func TestAHostAsksEveryAgentForASignature(t *testing.T) {
	f := newUsageSenderFixture(t)
	us := f.as.aiUsageStore
	us.RequireAgentSignatures(true)
	agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: "worker", HostID: "worker", Hostname: "worker"})
	require.NoError(t, err)
	subject := usage.UsageSubjectFor("worker", agent.PublicKey)
	record := func() []byte {
		return usageJSON(t, aiTestRecord(time.Now(), "worker", "h1", f.adminAccount, "m", 1, ""))
	}
	beat := usageJSON(t, usage.Heartbeat{Instance: "worker", Host: "h1", At: time.Now(), IntervalSeconds: 60})
	assert.Equal(t, dropSender, f.send(t, unsigned(subject, record())), "the first one")
	assert.Equal(t, dropSender, f.send(t, unsigned(usage.HeartbeatSubjectFor("worker", agent.PublicKey), beat)))
	assert.Empty(t, f.senders(t))
	assert.Equal(t, []string{agent.PublicKey}, f.unsignedAgents(t), "who is not counted is listed")
	us.gate.mu.Lock()
	assert.Empty(t, us.gate.senders, "a dropped message took of the agent's rate")
	us.gate.mu.Unlock()

	assert.Equal(t, "taken", f.send(t, signedBy(t, agent.Seed, subject, record())))
	assert.Equal(t, map[string]int{agent.PublicKey: 1}, f.senders(t))
	assert.Empty(t, f.unsignedAgents(t))
}

// TestTheAgentsThatDoNotSignAreListed: the host sees whose usage it would
// lose by asking for signatures: the paired agents under whose key a message
// came without one, until they sign. The rows of the instances say it too.
func TestTheAgentsThatDoNotSignAreListed(t *testing.T) {
	f := newUsageSenderFixture(t)
	us := f.as.aiUsageStore
	var agents []*user.Agent
	for _, name := range []string{"quiet", "old", "current", "removed"} {
		a, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: name, HostID: name, Hostname: name})
		require.NoError(t, err)
		agents = append(agents, a)
	}
	old, current, removed := agents[1], agents[2], agents[3]
	record := func(host string) []byte {
		return usageJSON(t, aiTestRecord(time.Now(), "worker", host, f.adminAccount, "m", 1, ""))
	}
	rows := func() map[string]bool {
		instances, err := us.Instances()
		require.NoError(t, err)
		out := map[string]bool{}
		for _, i := range instances {
			out[i.Host] = i.Unsigned
		}
		return out
	}
	assert.Empty(t, f.unsignedAgents(t))
	assert.Equal(t, "taken", f.send(t, unsigned(usage.UsageSubjectFor("worker", old.PublicKey), record("old"))))
	assert.Equal(t, "taken", f.send(t, signedBy(t, current.Seed, usage.UsageSubjectFor("worker", current.PublicKey), record("current"))))
	assert.Equal(t, "taken", f.send(t, unsigned(usage.UsageSubjectFor("worker", removed.PublicKey), record("removed"))))
	assert.Equal(t, dropSender, f.send(t, unsigned(usage.UsageSubjectFor("worker", f.loose.PublicKey), record("loose"))), "a service is no agent")
	assert.ElementsMatch(t, []string{old.PublicKey, removed.PublicKey}, f.unsignedAgents(t))
	assert.Equal(t, map[string]bool{"old": true, "current": false, "removed": true}, rows())

	require.NoError(t, f.as.Store().DeleteAgent(f.adminAccount, "removed"))
	assert.Equal(t, []string{old.PublicKey}, f.unsignedAgents(t), "an agent no longer on record")

	// Raised to a version that signs, it leaves the list.
	assert.Equal(t, "taken", f.send(t, signedBy(t, old.Seed, usage.UsageSubjectFor("worker", old.PublicKey), record("old"))))
	assert.Empty(t, f.unsignedAgents(t))
	assert.False(t, rows()["old"])
}

// TestAnAgentThatDoesNotSignIsOneLineOfTheLog: the first message of each
// agent without its signature is a line that names its account and its key
// and says whether it is counted; those after it are none.
func TestAnAgentThatDoesNotSignIsOneLineOfTheLog(t *testing.T) {
	const line = "ai usage: an agent reports without a signature"
	for name, asked := range map[string]bool{"counted": false, "asked for a signature": true} {
		t.Run(name, func(t *testing.T) {
			f := newUsageSenderFixture(t)
			us := f.as.aiUsageStore
			logs := &logCapture{}
			f.as.Logger.AttachPublisher(logs, "test", 0)
			us.RequireAgentSignatures(asked)
			agent, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.adminAccount, Name: "worker", HostID: "worker", Hostname: "worker"})
			require.NoError(t, err)
			for range 3 {
				record := usageJSON(t, aiTestRecord(time.Now(), "worker", "h1", f.adminAccount, "m", 1, ""))
				f.send(t, unsigned(usage.UsageSubjectFor("worker", agent.PublicKey), record))
			}
			// The logger publishes each line from a goroutine of its own.
			require.Eventually(t, func() bool { return strings.Contains(logs.all(), line) }, 5*time.Second, 5*time.Millisecond)
			time.Sleep(100 * time.Millisecond)
			out := logs.all()
			assert.Equal(t, 1, strings.Count(out, line), out)
			assert.Contains(t, out, agent.PublicKey)
			assert.Contains(t, out, f.adminAccount)
			counted := map[bool]string{true: "true", false: "false"}[!asked]
			assert.Regexp(t, `\\?"counted\\?":\s*\\?"?`+counted, out)
		})
	}
}
