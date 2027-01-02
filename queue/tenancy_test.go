package queue

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/job"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

// tenants is an identity store of several accounts, with API keys. The
// embedded interface is nil: the queue asks for nothing else of a store.
type tenants struct {
	admin.IdentityStore
	users map[string]*user.User // by account and public key
	keys  map[string]admin.APIKey
}

func (s *tenants) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if u, ok := s.users[accountID+"/"+publicKey]; ok {
		return u, nil
	}
	return nil, errors.New("not found")
}

func (s *tenants) LookupAPIKey(secret string) (admin.APIKey, bool) {
	k, ok := s.keys[secret]
	return k, ok
}

// lookupOnly hides everything of a store but the identity lookup.
type lookupOnly struct{ admin.IdentityLookup }

type caller struct{ account, publicKey, bearer string }

type tenancyFixture struct {
	t                         *testing.T
	qs                        *QueueServer
	adminID, a, b             string
	root, clerk, alice, bob   caller
	viewer, rootKey, aliceKey caller
}

// newTenancyFixture serves the routes for an ADMIN account and the tenants
// a and b. options turns the store and the admin account into the server's
// options.
func newTenancyFixture(t *testing.T, options func(ids *tenants, adminID string) []Option) *tenancyFixture {
	t.Helper()
	ids := &tenants{users: map[string]*user.User{}, keys: map[string]admin.APIKey{}}
	account := func() (nkeys.KeyPair, string) {
		kp, err := nkeys.CreateAccount()
		if err != nil {
			t.Fatal(err)
		}
		id, _ := kp.PublicKey()
		return kp, id
	}
	member := func(kp nkeys.KeyPair, accountID, email, role string) caller {
		u, _ := nkeys.CreateUser()
		pk, _ := u.PublicKey()
		ids.users[accountID+"/"+pk] = &user.User{UserBase: user.UserBase{PublicKey: pk, Roles: []string{role}}, Email: email}
		return caller{accountID, pk, token(t, kp, pk, time.Now().Add(time.Hour))}
	}
	key := func(c caller, secret string) caller {
		ids.keys[secret] = admin.APIKey{ID: secret, AccountID: c.account, PublicKey: c.publicKey}
		return caller{c.account, c.publicKey, secret}
	}
	f := &tenancyFixture{t: t}
	adminKP, adminID := account()
	aKP, a := account()
	bKP, b := account()
	f.adminID, f.a, f.b = adminID, a, b
	f.root = member(adminKP, adminID, "root@example.com", user.RoleAdministrator)
	f.clerk = member(adminKP, adminID, "clerk@example.com", user.RoleUser)
	f.alice = member(aKP, a, "alice@example.com", user.RoleAdministrator)
	f.viewer = member(aKP, a, "viewer@example.com", user.RoleViewer)
	f.bob = member(bKP, b, "bob@example.com", user.RoleUser)
	f.rootKey = key(f.root, admin.APIKeyPrefix+"root")
	f.aliceKey = key(f.alice, admin.APIKeyPrefix+"alice")

	certPEM, keyPEM, err := pki.NewCertificateAndPrivateKeyPEM(&pki.CertificateOptions{
		CommonName: "localhost", Org: "test", SANS: []string{"localhost"}, IsSelfSigned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	qs, err := NewQueueServer(&server.ServerOptions{
		Application: "platform", Component: "queue_test",
		Certificate: certPEM, PrivateKey: keyPEM, CA: certPEM,
		TrustedAccounts: []string{adminID, a, b},
		Metadata:        map[string]interface{}{"storeLocation": filepath.Join(t.TempDir(), "queue.db")},
	}, options(ids, adminID)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { qs.st.Close() })
	qs.MessengerClient = newTestMessenger(t)
	qs.AddHandlers()
	t.Cleanup(qs.queue.Stop)
	f.qs = qs
	return f
}

func hosted(ids *tenants, adminID string) []Option {
	return []Option{WithIdentities(ids), WithAdminAccount(adminID)}
}

func (f *tenancyFixture) call(c caller, method, path, body string) (int, string) {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Blackbox-AccountID", c.account)
	r.Header.Set("Authorization", "Bearer "+c.bearer)
	rr := httptest.NewRecorder()
	f.qs.Router.ServeHTTP(rr, r)
	return rr.Code, rr.Body.String()
}

// submit posts a job as c and waits until the relay has stored it.
func (f *tenancyFixture) submit(c caller) string {
	f.t.Helper()
	code, body := f.call(c, "POST", "/api/v1/queue", `{"service":"media","name":"thumbnail","payload":{"item":"7"}}`)
	var made struct{ ID string }
	if err := json.Unmarshal([]byte(body), &made); err != nil || code != http.StatusCreated {
		f.t.Fatalf("submit: %d %s", code, body)
	}
	f.stored(made.ID)
	return made.ID
}

func (f *tenancyFixture) stored(id string) {
	f.t.Helper()
	waitFor(f.t, "job in store", func() bool { _, err := f.qs.st.GetJob(id); return err == nil })
}

func (f *tenancyFixture) list(c caller, query string) []string {
	f.t.Helper()
	code, body := f.call(c, "GET", "/api/v1/queue"+query, "")
	var records []Record
	if err := json.Unmarshal([]byte(body), &records); err != nil || code != http.StatusOK || records == nil {
		f.t.Fatalf("list: %d %s", code, body)
	}
	ids := []string{}
	for _, r := range records {
		ids = append(ids, r.Job.ID)
	}
	slices.Sort(ids)
	return ids
}

func (f *tenancyFixture) wantList(name string, c caller, query string, want ...string) {
	f.t.Helper()
	slices.Sort(want)
	if got := f.list(c, query); !slices.Equal(got, want) {
		f.t.Errorf("%s: GET /api/v1/queue%s = %v, want %v", name, query, got, want)
	}
}

func (f *tenancyFixture) wantGet(name string, c caller, id string, want int) {
	f.t.Helper()
	if got, body := f.call(c, "GET", "/api/v1/queue/"+id, ""); got != want {
		f.t.Errorf("%s: GET one = %d %s, want %d", name, got, body, want)
	}
}

// TestAnAccountSeesItsOwnJobs: the list and the single read answer the jobs
// of the caller's account; a super administrator reads every account's, and
// neither an administrator's API key nor another user of the ADMIN account
// does; a job with no recorded account is a super administrator's to see.
func TestAnAccountSeesItsOwnJobs(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	ofA, ofB, ofAdmin := f.submit(f.alice), f.submit(f.bob), f.submit(f.root)

	// As an earlier version stored it, and as a producer dispatches one.
	old := job.New("media", "thumbnail", nil)
	if err := f.qs.st.PutJob(old); err != nil {
		t.Fatal(err)
	}
	plain, named := job.New("media", "thumbnail", nil), job.New("media", "thumbnail", nil)
	named.AccountID = f.a
	for _, j := range []*job.Job{plain, named} {
		if err := j.Dispatch(f.qs.MessengerClient); err != nil {
			t.Fatal(err)
		}
		f.stored(j.ID)
	}

	f.wantList("a's administrator", f.alice, "", ofA, named.ID)
	f.wantList("a's viewer", f.viewer, "", ofA, named.ID)
	f.wantList("a's API key", f.aliceKey, "", ofA, named.ID)
	f.wantList("b's user", f.bob, "", ofB)
	f.wantList("a user of ADMIN", f.clerk, "", ofAdmin)
	f.wantList("the administrator's key", f.rootKey, "", ofAdmin)
	f.wantList("the super administrator", f.root, "", ofA, ofB, ofAdmin, old.ID, plain.ID, named.ID)

	// Only the super administrator names an account.
	f.wantList("the super administrator", f.root, "?account_id="+f.b, ofB)
	f.wantList("a's administrator", f.alice, "?account_id="+f.b, ofA, named.ID)
	f.wantList("the administrator's key", f.rootKey, "?account_id="+f.b, ofAdmin)

	f.wantGet("a's administrator", f.alice, ofA, 200)
	f.wantGet("a's viewer", f.viewer, ofA, 200)
	for name, c := range map[string]caller{"b's user": f.bob, "a user of ADMIN": f.clerk, "the administrator's key": f.rootKey} {
		f.wantGet(name, c, ofA, 404)
	}
	for _, id := range []string{old.ID, plain.ID} {
		for name, c := range map[string]caller{"a's administrator": f.alice, "a user of ADMIN": f.clerk, "the administrator's key": f.rootKey} {
			f.wantGet(name, c, id, 404)
		}
	}
	for _, id := range []string{ofA, ofB, old.ID, plain.ID} {
		f.wantGet("the super administrator", f.root, id, 200)
	}

	// Another account's job answers as an unknown one.
	_, foreign := f.call(f.bob, "GET", "/api/v1/queue/"+ofA, "")
	_, unknown := f.call(f.bob, "GET", "/api/v1/queue/"+job.NewID(), "")
	if foreign != unknown {
		t.Errorf("another account's job answers %q, an unknown one %q", foreign, unknown)
	}
}

// TestWithoutTheAdminAccountNobodyCrosses: a host that names no admin
// account, or whose identities hold no roles, has no super administrator.
func TestWithoutTheAdminAccountNobodyCrosses(t *testing.T) {
	for name, options := range map[string]func(*tenants, string) []Option{
		"no admin account": func(ids *tenants, _ string) []Option { return []Option{WithIdentities(ids)} },
		"no identities":    func(_ *tenants, adminID string) []Option { return []Option{WithAdminAccount(adminID)} },
		"no identity store": func(ids *tenants, adminID string) []Option {
			return []Option{WithIdentities(lookupOnly{ids}), WithAdminAccount(adminID)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTenancyFixture(t, options)
			ofA, ofAdmin := f.submit(f.alice), f.submit(f.root)
			f.wantList("the administrator", f.root, "", ofAdmin)
			f.wantList("the administrator", f.root, "?account_id="+f.a, ofAdmin)
			f.wantGet("the administrator", f.root, ofA, 404)
			f.wantList("a", f.alice, "", ofA)
		})
	}
}

// TestASubmittedJobIsTheCallers: the job carries the caller's account and
// identity to the workers, a viewer submits none, and nobody submits as
// another account or takes over a job by its id.
func TestASubmittedJobIsTheCallers(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	queued := make(chan *job.Job, 16)
	if _, err := f.qs.MessengerClient.Client.Subscribe("job.queue.>", func(j *job.Job) { queued <- j }); err != nil {
		t.Fatal(err)
	}
	next := func() *job.Job {
		t.Helper()
		select {
		case j := <-queued:
			return j
		case <-time.After(5 * time.Second):
			t.Fatal("no job reached the workers")
			return nil
		}
	}

	ofA := f.submit(f.alice)
	if j := next(); j.ID != ofA || j.AccountID != f.a || j.Identity != f.alice.publicKey {
		t.Errorf("the workers got %+v", j)
	}
	// The body does not say who submits.
	if code, body := f.call(f.alice, "POST", "/api/v1/queue", `{"service":"media","name":"thumbnail","identity":"someone"}`); code != http.StatusCreated {
		t.Fatalf("submit: %d %s", code, body)
	}
	if j := next(); j.Identity != f.alice.publicKey {
		t.Errorf("identity %q, want the caller's", j.Identity)
	}
	made := &job.Job{ID: ofA}
	if err := made.DispatchStatus(f.qs.MessengerClient, &job.StatusOptions{State: job.StateComplete, Result: "a's result"}); err != nil {
		t.Fatal(err)
	}
	// A job the relay never saw: its status alone is on record.
	direct := job.New("media", "thumbnail", nil)
	if err := direct.DispatchStatus(f.qs.MessengerClient, &job.StatusOptions{State: job.StateComplete, Result: "direct"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ofA, direct.ID} {
		waitFor(t, "status in store", func() bool { st, _ := f.qs.st.GetJobStatus(id); return st != nil })
	}

	count := func() int { records, _ := f.qs.st.ListRecords(); return len(records) }
	before := count()
	with := func(more string) string { return `{"service":"media","name":"thumbnail",` + more + `}` }
	for _, c := range []struct {
		name string
		by   caller
		body string
		want int
	}{
		{"a viewer", f.viewer, with(`"payload":1`), 403},
		{"as another account", f.bob, with(`"account_id":"` + f.a + `"`), 403},
		{"a super administrator as another account", f.root, with(`"account_id":"` + f.a + `"`), 403},
		{"over another account's job", f.bob, with(`"id":"` + ofA + `"`), 409},
		{"a super administrator over another account's job", f.root, with(`"id":"` + ofA + `"`), 409},
		{"over a job known by its status alone", f.bob, with(`"id":"` + direct.ID + `"`), 409},
		{"a wildcard id", f.bob, with(`"id":"*"`), 400},
		{"a name of two tokens", f.bob, `{"service":"media","name":"a.b"}`, 400},
		{"a wildcard service", f.bob, `{"service":"*","name":"thumbnail"}`, 400},
		{"a line break in the service", f.bob, `{"service":"a\r\nPUB","name":"thumbnail"}`, 400},
	} {
		if got, body := f.call(c.by, "POST", "/api/v1/queue", c.body); got != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, got, body, c.want)
		}
	}

	// The relay holds it too, for a request that came around the check.
	taken := &job.Job{ID: ofA, Service: "media", Name: "thumbnail", AccountID: f.b}
	last := job.New("media", "last", nil)
	for _, j := range []*job.Job{taken, last} {
		if err := j.Dispatch(f.qs.MessengerClient); err != nil {
			t.Fatal(err)
		}
	}
	if j := next(); j.ID != last.ID {
		t.Errorf("the workers got %+v, want the last job alone", j)
	}
	if got := count(); got != before+1 {
		t.Errorf("%d jobs on record, want %d", got, before+1)
	}
	if j, err := f.qs.st.GetJob(ofA); err != nil || j.AccountID != f.a {
		t.Errorf("a's job is now %+v (%v)", j, err)
	}
	f.wantGet("b's user", f.bob, ofA, 404)
	// The owner may send its own again.
	if code, body := f.call(f.alice, "POST", "/api/v1/queue", with(`"id":"`+ofA+`"`)); code != http.StatusCreated {
		t.Errorf("the owner's own id: %d %s", code, body)
	}
}

// TestADeletedAccountsJobsGo: its jobs and what became of them are removed,
// its tokens are refused and another job of it is not taken; the others keep
// theirs.
func TestADeletedAccountsJobsGo(t *testing.T) {
	f := newTenancyFixture(t, hosted)
	mine, other := f.submit(f.alice), f.submit(f.bob)
	for _, id := range []string{mine, other} {
		if err := f.qs.st.PutJobStatus(&job.Status{JobID: id}); err != nil {
			t.Fatal(err)
		}
	}
	f.qs.AccountDeleted("")
	f.qs.AccountDeleted(f.a)
	f.qs.AccountDeleted(f.a)
	if _, err := f.qs.st.GetJob(mine); !errors.Is(err, ErrNotFound) {
		t.Errorf("the job of the deleted account: %v", err)
	}
	if st, err := f.qs.st.GetJobStatus(mine); st != nil || err != nil {
		t.Errorf("its status: %+v %v", st, err)
	}
	if code, _ := f.call(f.alice, "POST", "/api/v1/queue", `{"service":"media","name":"thumbnail","payload":{}}`); code != http.StatusUnauthorized {
		t.Errorf("another job of it: %d", code)
	}
	if got := f.list(f.bob, ""); len(got) != 1 || got[0] != other {
		t.Errorf("the other account's jobs: %v", got)
	}
	if st, err := f.qs.st.GetJobStatus(other); st == nil || err != nil {
		t.Errorf("the other's status: %+v %v", st, err)
	}
}
