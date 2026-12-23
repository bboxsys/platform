package admin

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/queue"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The subjects of one job of the queue (package job), as the matrix below
// asks about them.
const (
	requestSubject = "job.request.media.thumbnail"
	offerSubject   = "job.queue.media.thumbnail"
	statusSubject  = "job.status.some-job"
)

// queueFixture is an operator-mode server and the account "queue", where
// cmd/admin connects the queue server, on service sessions.
type queueFixture struct {
	*vaultFixture
	hub     *natsd.Server
	account string
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	f := &queueFixture{vaultFixture: newVaultFixture(t)}
	f.hub = startOperatorHubWith(t, f.as, func(*natsd.Options) {})
	account, err := f.as.Store().GetAccountByName("queue")
	require.NoError(t, err)
	require.Empty(t, account.ID, "the account is made by the first session")
	session, err := f.as.NewServiceSession("queue", "server")
	require.NoError(t, err)
	t.Cleanup(session.Close)
	f.account = session.Credentials().AccountID
	return f
}

func (f *queueFixture) connect(t *testing.T, token, seed string) *nats.Conn {
	t.Helper()
	claims, err := jwt.DecodeUserClaims(token)
	require.NoError(t, err)
	nc, err := nats.Connect(f.hub.ClientURL(), nats.UserJWTAndSeed(token, seed),
		nats.CustomInboxPrefix(user.AgentInboxPrefix(claims.Subject)),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

// session, person, agent and file connect with the JWT the admin issues
// each kind of identity.
func (f *queueFixture) session(t *testing.T, account, service string) *nats.Conn {
	t.Helper()
	s, err := f.as.NewServiceSessionByID(account, service)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	c := s.Credentials()
	return f.connect(t, c.JWT, c.Seed)
}

func (f *queueFixture) person(t *testing.T, account, email, role string) *nats.Conn {
	t.Helper()
	u, err := f.as.Store().NewUser(&user.UserConfig{Email: email, Password: "pw", Roles: []string{role}, AccountID: account})
	require.NoError(t, err)
	kp, err := f.as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	token, err := u.MintToken(kp, time.Hour)
	require.NoError(t, err)
	return f.connect(t, token, u.Seed)
}

func (f *queueFixture) agent(t *testing.T, account, name string, p *user.NATSPermissions) *nats.Conn {
	t.Helper()
	a, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: account, Name: name, HostID: name, Hostname: name, Permissions: p})
	require.NoError(t, err)
	token, _, err := f.as.issueAgentJWT(account, a)
	require.NoError(t, err)
	return f.connect(t, token, a.Seed)
}

func (f *queueFixture) file(t *testing.T, account, name string, p *user.NATSPermissions) *nats.Conn {
	t.Helper()
	s, err := f.as.Store().NewService(&user.UserConfig{AccountID: account, Name: name, Permissions: p})
	require.NoError(t, err)
	kp, err := f.as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	file, err := credentialsFile(&s.UserBase, s.Name, false, kp, time.Hour)
	require.NoError(t, err)
	token, err := jwt.ParseDecoratedJWT(file)
	require.NoError(t, err)
	return f.connect(t, token, s.Seed)
}

// settle returns once everything the server has already routed to nc is in
// nc's subscriptions: a message to its own inbox, which every identity
// hears, comes after it. from is a connection of nc's account.
func settle(t *testing.T, nc, from *nats.Conn) {
	t.Helper()
	inbox := nc.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, nc.Flush())
	require.NoError(t, from.Publish(inbox, nil))
	_, err = sub.NextMsg(5 * time.Second)
	require.NoError(t, err)
}

// TestWhoReachesTheQueuesSubjects is the table of docs/DEVELOPER.md section
// 9: which identity may ask for a job, offer one to the workers and report
// on one, and which may hear each, over NATS in the queue's account.
// Without an entry an administrator wrote, only the sessions of the admin's
// process and the account's administrators reach any of it.
func TestWhoReachesTheQueuesSubjects(t *testing.T) {
	f := newQueueFixture(t)
	relay := f.session(t, f.account, "server")
	tenant := f.session(t, f.tenant, "server")

	bound := job.AccountRequestSubject(f.tenant, "media", "thumbnail")
	foreign := job.AccountRequestSubject(f.other, "media", "thumbnail")
	everything := []string{requestSubject, bound, foreign, offerSubject, statusSubject}

	workerLists := &user.NATSPermissions{
		PublishAllow:   append(user.MachinePublishSubjects(), job.StatusWildcard),
		SubscribeAllow: []string{offerSubject + " " + messenger.QUEUE_GROUP},
	}
	producerLists := &user.NATSPermissions{
		PublishAllow: append(user.MachinePublishSubjects(), job.AccountRequestSubject(f.tenant, "*", "*")),
	}
	relayLists := &user.NATSPermissions{
		PublishAllow:   append(user.BaselinePublishSubjects(), job.RequestSubject("*", "*"), job.QueueSubject("*", "*")),
		SubscribeAllow: []string{job.RequestWildcard, job.StatusWildcard},
	}

	for _, who := range []struct {
		name      string
		nc        *nats.Conn
		in        *nats.Conn // a session of its account
		publishes []string
		hears     []string
		works     bool // takes jobs in the workers' group
	}{
		{"a service session", f.session(t, f.account, "worker"), relay, everything, everything, true},
		{"an administrator", f.person(t, f.account, "root@queue.example.com", user.RoleAdministrator), relay, everything, everything, true},
		{"a user", f.person(t, f.account, "user@queue.example.com", user.RoleUser), relay, nil, nil, false},
		{"a viewer", f.person(t, f.account, "viewer@queue.example.com", user.RoleViewer), relay, nil, nil, false},
		{"an agent without permissions", f.agent(t, f.account, "plain", nil), relay, nil, nil, false},
		{"an agent with a worker's", f.agent(t, f.account, "worker", workerLists), relay, []string{statusSubject}, nil, true},
		{"an agent bound to the tenant's requests", f.agent(t, f.account, "producer", producerLists), relay, []string{bound}, nil, false},
		{"a credentials file without permissions", f.file(t, f.account, "plain-file", nil), relay, nil, nil, false},
		{"a credentials file with a worker's", f.file(t, f.account, "worker-file", workerLists), relay, []string{statusSubject}, nil, true},
		{"a credentials file with the relay's", f.file(t, f.account, "relay-file", relayLists), relay,
			[]string{requestSubject, offerSubject}, []string{requestSubject, statusSubject}, false},
		{"another account's service session", tenant, tenant, nil, nil, false},
		{"another account's administrator", f.person(t, f.tenant, "root@tenant.example.com", user.RoleAdministrator), tenant, nil, nil, false},
		{"another account's agent with a worker's", f.agent(t, f.tenant, "tenant-worker", workerLists), tenant, nil, nil, false},
	} {
		t.Run(who.name, func(t *testing.T) {
			// What of its publishing arrives in the queue's account.
			all, err := relay.SubscribeSync("job.>")
			require.NoError(t, err)
			require.NoError(t, relay.Flush())
			for _, s := range everything {
				require.NoError(t, who.nc.Publish(s, []byte("forged")))
			}
			require.NoError(t, who.nc.Flush())
			settle(t, relay, relay)
			var arrived []string
			for n, _, _ := all.Pending(); n > 0; n-- {
				m, err := all.NextMsg(time.Second)
				require.NoError(t, err)
				arrived = append(arrived, m.Subject)
			}
			require.NoError(t, all.Unsubscribe())
			assert.ElementsMatch(t, who.publishes, arrived, "publishes")

			// What it hears of the queue's account.
			var subs []*nats.Subscription
			for _, s := range append([]string{"job.>", ">", job.RequestWildcard, job.AccountRequestWildcard, "job.queue.>", job.StatusWildcard}, everything...) {
				sub, err := who.nc.SubscribeSync(s)
				require.NoError(t, err)
				subs = append(subs, sub)
			}
			other, err := who.nc.QueueSubscribeSync(offerSubject, "others")
			require.NoError(t, err)
			subs = append(subs, other)
			group, err := who.nc.QueueSubscribeSync(offerSubject, messenger.QUEUE_GROUP)
			require.NoError(t, err)
			require.NoError(t, who.nc.Flush())
			for _, s := range everything {
				require.NoError(t, relay.Publish(s, []byte("of the queue")))
			}
			require.NoError(t, relay.Flush())
			settle(t, who.nc, who.in)
			var heard []string
			for _, sub := range subs {
				for n, _, _ := sub.Pending(); n > 0; n-- {
					m, err := sub.NextMsg(time.Second)
					require.NoError(t, err)
					if !slices.Contains(everything, m.Subject) {
						continue // its own inbox, under ">"
					}
					if !slices.Contains(heard, m.Subject) {
						heard = append(heard, m.Subject)
					}
				}
				require.NoError(t, sub.Unsubscribe())
			}
			assert.ElementsMatch(t, who.hears, heard, "hears")
			taken, _, err := group.Pending()
			require.NoError(t, err)
			assert.Equal(t, who.works, taken == 1, "takes jobs in the workers' group (%d)", taken)
			require.NoError(t, group.Unsubscribe())
			require.NoError(t, who.nc.Flush())
		})
	}
}

// TestNobodyForgesAJobThroughAService: the queue's API is answered by a
// session that may publish on every subject of the account, so a call whose
// reply subject is one of the queue's would have the service publish there
// for a caller that may not. The service answers inboxes alone.
func TestNobodyForgesAJobThroughAService(t *testing.T) {
	f := newQueueFixture(t)
	relay := f.session(t, f.account, "server")
	st, err := queue.NewStore(&queue.StoreOptions{Location: filepath.Join(t.TempDir(), "queue.db"), Application: "platform", Component: "queue_test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	served := make(chan struct{}, 16)
	s, err := natsapi.New(natsapi.Options{Service: "queue_server", Logger: logger.NewLogger("test", "queue"), Handler: jobEcho(served)})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	require.NoError(t, s.Serve(f.account, relay))
	mc, err := messenger.NewClientFromConn(relay, "platform", "queue_test")
	require.NoError(t, err)
	q := &queue.Queue{Store: st, MessengerClient: mc, Logger: logger.NewLogger("test", "queue")}
	require.NoError(t, q.Start())
	t.Cleanup(q.Stop)

	workers := f.session(t, f.account, "worker")
	offers, err := workers.SubscribeSync("job.queue.>")
	require.NoError(t, err)
	require.NoError(t, workers.Flush())
	require.NoError(t, relay.Flush())

	newCall := func() *nats.Msg {
		call := nats.NewMsg("api.queue_server.GET.queue")
		call.Header.Set(natsapi.HeaderReplyToken, "made-up")
		call.Header.Set(natsapi.HeaderPath, "/api/v1/queue")
		return call
	}
	for name, nc := range map[string]*nats.Conn{
		"a user":             f.person(t, f.account, "user@queue.example.com", user.RoleUser),
		"an agent":           f.agent(t, f.account, "plain", nil),
		"a credentials file": f.file(t, f.account, "plain-file", nil),
	} {
		for _, reply := range []string{requestSubject, offerSubject, "job.status.forged"} {
			call := newCall()
			call.Reply = reply
			require.NoError(t, nc.PublishMsg(call), name)
		}
		// The same call with an inbox is answered, so it is the reply
		// subject that is refused above.
		_, err := nc.RequestMsg(newCall(), 5*time.Second)
		require.NoError(t, err, name)
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the call with an inbox did not reach the handler", name)
		}
	}
	// The service handles each call on a goroutine of its own.
	time.Sleep(200 * time.Millisecond)
	settle(t, relay, workers)
	settle(t, workers, relay)
	n, _, err := offers.Pending()
	require.NoError(t, err)
	assert.Zero(t, n, "a job reached the workers")
	assert.Empty(t, served, "a call that names a job subject for its reply was served")
	records, err := st.ListRecords()
	require.NoError(t, err)
	assert.Empty(t, records)
	status, err := st.GetJobStatus("forged")
	require.NoError(t, err)
	assert.Nil(t, status)
}

// jobEcho answers every call with a body that is a job and a status.
func jobEcho(served chan<- struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served <- struct{}{}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "forged", "service": "media", "name": "thumbnail", "job_id": "forged", "state": job.StateComplete})
	})
}
