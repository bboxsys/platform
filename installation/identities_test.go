package installation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handClock is a clock a test moves by hand.
type handClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *handClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *handClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// resolveServer answers the resolve route from its records.
type resolveServer struct {
	*httptest.Server
	mu       sync.Mutex
	accounts map[string]string
	ids      map[string]client.ResolvedIdentity // by public key
	keys     map[string]client.ResolvedIdentity // by API key
	// status, when set, is answered in place of an answer, with body.
	status int
	body   string
	// hold, when set, is waited for before an answer.
	hold     chan struct{}
	asked    []client.ResolveRequest
	requests []*http.Request
}

func newResolveServer(t *testing.T) *resolveServer {
	t.Helper()
	a := &resolveServer{accounts: map[string]string{}, ids: map[string]client.ResolvedIdentity{}, keys: map[string]client.ResolvedIdentity{}}
	a.Server = httptest.NewTLSServer(a)
	t.Cleanup(a.Close)
	return a
}

func (a *resolveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q client.ResolveRequest
	_ = json.NewDecoder(r.Body).Decode(&q)
	a.mu.Lock()
	a.asked = append(a.asked, q)
	a.requests = append(a.requests, r)
	hold := a.hold
	a.mu.Unlock()
	if hold != nil {
		<-hold
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status != 0 {
		w.WriteHeader(a.status)
		fmt.Fprint(w, a.body)
		return
	}
	out := client.ResolveAnswer{Identities: []client.ResolvedIdentity{}}
	if name, ok := a.accounts[q.AccountID]; ok {
		out.Account = &client.ResolvedAccount{ID: q.AccountID, Name: name}
	}
	for _, k := range q.PublicKeys {
		if id, ok := a.ids[k]; ok && id.AccountID == q.AccountID {
			out.Identities = append(out.Identities, id)
		}
	}
	for _, id := range a.ids {
		if id.Kind == client.IdentityKindService && id.AccountID == q.AccountID && slices.Contains(q.Services, id.Name) {
			out.Identities = append(out.Identities, id)
		}
	}
	if id, ok := a.keys[q.APIKey]; ok {
		out.Identities = append(out.Identities, id)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (a *resolveServer) set(change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change()
}

// count is how many requests there were, and forgets them.
func (a *resolveServer) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.asked)
	a.asked = nil
	return n
}

// lineSink keeps what a logger publishes.
type lineSink struct {
	mu        sync.Mutex
	b         bytes.Buffer
	publicKey string
}

func (s *lineSink) PublishRaw(_ string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Write(append(data, '\n'))
	return nil
}
func (s *lineSink) IsConnected() bool { return true }
func (s *lineSink) PublicKey() string { return s.publicKey }
func (s *lineSink) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Split(strings.TrimSpace(s.b.String()), "\n")
}

func userKey(t *testing.T) string {
	t.Helper()
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	pub, err := kp.PublicKey()
	require.NoError(t, err)
	return pub
}

type identitiesFixture struct {
	*Identities
	admin *resolveServer
	clock *handClock
	logs  *lineSink
	key   string // a user on record in the account ACCT
}

func newIdentitiesFixture(t *testing.T) *identitiesFixture {
	t.Helper()
	f := &identitiesFixture{admin: newResolveServer(t), clock: &handClock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}, key: userKey(t),
		logs: &lineSink{publicKey: userKey(t)}}
	l := logger.NewLogger("unit_testing", "installation")
	l.AttachPublisher(f.logs, "test", 0)
	f.admin.accounts["ACCT"] = "acct"
	f.admin.ids[f.key] = client.ResolvedIdentity{AccountID: "ACCT", PublicKey: f.key, Kind: client.IdentityKindUser, ID: "ACCT:p@example.com",
		Email: "p@example.com", Name: "A Person", FirstName: "A", LastName: "Person", Roles: []string{user.RoleAdministrator}, TokensValidAfter: 7}
	var err error
	f.Identities, err = NewIdentities(IdentitiesOptions{AdminURL: f.admin.URL, Token: func() (string, error) { return "own-token", nil },
		Account: "OWN", Client: f.admin.Client(), Log: l, Now: f.clock.now})
	require.NoError(t, err)
	return f
}

// who asks for the user and says "somebody", "nobody" or "unavailable".
func (f *identitiesFixture) who(t *testing.T) string {
	t.Helper()
	u, err := f.GetUserByPublicKey("ACCT", f.key)
	switch {
	case errors.Is(err, client.ErrIdentitiesUnavailable):
		return "unavailable"
	case err != nil:
		t.Fatalf("an error that is no silence: %v", err)
	case u.PublicKey == "":
		return "nobody"
	}
	return "somebody"
}

func TestIdentitiesAnswerWhatTheStoreDoes(t *testing.T) {
	f := newIdentitiesFixture(t)
	agent, sv := userKey(t), userKey(t)
	f.admin.ids[agent] = client.ResolvedIdentity{AccountID: "ACCT", PublicKey: agent, Kind: client.IdentityKindAgent, ID: "h1", Name: "reader", FirstName: "h1.example.com",
		// An e-mail makes a person: one of a machine is not taken over.
		Email: "agent@example.com"}
	f.admin.ids[sv] = client.ResolvedIdentity{AccountID: "ACCT", PublicKey: sv, Kind: client.IdentityKindService, ID: "ACCT:writer", Name: "writer", FirstName: "writer",
		Capabilities: []string{client.CapabilityAgentsManage}}

	u, err := f.GetUserByPublicKey("ACCT", f.key)
	require.NoError(t, err)
	assert.Equal(t, &user.User{UserBase: user.UserBase{ID: "ACCT:p@example.com", AccountID: "ACCT", PublicKey: f.key, Roles: []string{user.RoleAdministrator}, TokensValidAfter: 7},
		Email: "p@example.com", FirstName: "A", LastName: "Person"}, u)
	u.Roles[0] = "changed"
	again, err := f.GetUserByPublicKey("ACCT", f.key)
	require.NoError(t, err)
	assert.Equal(t, []string{user.RoleAdministrator}, again.Roles, "what a caller changes is its own")
	u, err = f.GetUserByPublicKey("ACCT", agent)
	require.NoError(t, err)
	assert.Empty(t, u.Email)
	assert.Equal(t, "h1.example.com", u.FirstName)

	names, err := f.IdentitiesByPublicKey("ACCT", []string{f.key, agent, sv, userKey(t), "", "no key"})
	require.NoError(t, err)
	assert.Equal(t, map[string]client.IdentityName{f.key: {Kind: "user", Name: "A Person"}, agent: {Kind: "agent", Name: "reader"}, sv: {Kind: "service", Name: "writer"}}, names)

	for key, want := range map[string]bool{sv: true, agent: false, f.key: false, userKey(t): false} {
		held, err := f.HasCapability("ACCT", key, client.CapabilityAgentsManage)
		require.NoError(t, err)
		assert.Equal(t, want, held)
	}
	held, err := f.HasCapability("ACCT", sv, client.CapabilityGatewayKeys)
	require.NoError(t, err)
	assert.False(t, held)

	a, err := f.GetAccountByID("ACCT")
	require.NoError(t, err)
	assert.Equal(t, "ACCT", a.ID)
	assert.Equal(t, "acct", a.Name)
	for _, id := range []string{"", "NOWHERE"} {
		_, err = f.GetAccountByID(id)
		assert.Error(t, err)
		assert.NotErrorIs(t, err, client.ErrIdentitiesUnavailable)
	}

	f.admin.count()
	for range 2 {
		services, err := f.Services("ACCT", []string{"writer", "nobody", "writer"})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"writer": sv}, services)
	}
	assert.Equal(t, 2, f.admin.count(), "whose key it is now: never cached")

	// What can be no identity is asked of nobody.
	for _, c := range [][2]string{{"", f.key}, {"ACCT", ""}, {"ACCT", "UNOKEY"}} {
		u, err := f.GetUserByPublicKey(c[0], c[1])
		require.NoError(t, err)
		assert.Empty(t, u.PublicKey)
	}
	assert.Zero(t, f.admin.count())
	// Each request is the process's own.
	r := f.admin.requests[0]
	assert.Equal(t, "Bearer own-token", r.Header.Get("Authorization"))
	assert.Equal(t, "OWN", r.Header.Get("X-Blackbox-AccountID"))
}

func TestNewIdentitiesNeedsAnAddressAndAToken(t *testing.T) {
	token := func() (string, error) { return "x", nil }
	for _, o := range []IdentitiesOptions{{Token: token}, {AdminURL: "https://admin.example.com"}, {AdminURL: "http://admin.example.com", Token: token}} {
		i, err := NewIdentities(o)
		assert.Error(t, err)
		assert.Nil(t, i)
	}
}

func TestADeletedIdentityStopsWithinTheCache(t *testing.T) {
	f := newIdentitiesFixture(t)
	require.Equal(t, "somebody", f.who(t))
	record := f.admin.ids[f.key]
	f.admin.set(func() { delete(f.admin.ids, f.key) })
	f.clock.add(identityFresh - time.Millisecond)
	assert.Equal(t, "somebody", f.who(t))
	assert.Equal(t, 1, f.admin.count(), "an answer is used for 10 s without asking")
	f.clock.add(time.Millisecond)
	assert.Equal(t, "nobody", f.who(t))

	// "Nobody" is used for 2 s, so that an identity made now is soon there.
	f.admin.set(func() { f.admin.ids[f.key] = record })
	f.clock.add(nobodyFresh - time.Millisecond)
	assert.Equal(t, "nobody", f.who(t))
	assert.Equal(t, 1, f.admin.count())
	f.clock.add(time.Millisecond)
	assert.Equal(t, "somebody", f.who(t))

	// A revocation, a role taken away and a capability alike.
	f.admin.set(func() {
		record.TokensValidAfter, record.Roles = 99, []string{user.RoleViewer}
		f.admin.ids[f.key] = record
	})
	f.clock.add(identityFresh)
	u, err := f.GetUserByPublicKey("ACCT", f.key)
	require.NoError(t, err)
	assert.Equal(t, int64(99), u.TokensValidAfter)
	assert.Equal(t, []string{user.RoleViewer}, u.Roles)
}

func TestTheCacheNeverServesSomebodyPastSixtySeconds(t *testing.T) {
	for name, silence := range map[string]func(a *resolveServer){
		"a 503":               func(a *resolveServer) { a.status = http.StatusServiceUnavailable },
		"a refusal":           func(a *resolveServer) { a.status = http.StatusForbidden },
		"a 404":               func(a *resolveServer) { a.status, a.body = http.StatusNotFound, `{"account":null,"identities":[]}` },
		"a redirect":          func(a *resolveServer) { a.status = http.StatusFound },
		"what is no JSON":     func(a *resolveServer) { a.status, a.body = http.StatusOK, "<html>" },
		"an answer of no use": func(a *resolveServer) { a.status, a.body = http.StatusOK, "{}" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newIdentitiesFixture(t)
			require.Equal(t, "somebody", f.who(t))
			assert.True(t, f.Available())
			f.admin.set(func() { silence(f.admin) })
			f.clock.add(identityFresh)
			f.admin.count()
			assert.Equal(t, "somebody", f.who(t), "the old answer while the admin server is silent")
			assert.False(t, f.Available())
			assert.Equal(t, 1, f.admin.count())
			f.clock.add(identityHoldOff - time.Millisecond)
			assert.Equal(t, "somebody", f.who(t))
			assert.Zero(t, f.admin.count(), "nothing is sent for 1 s after a failure")
			f.clock.add(time.Millisecond)
			assert.Equal(t, "somebody", f.who(t))
			assert.Equal(t, 1, f.admin.count())

			f.clock.add(identityStale - identityFresh - identityHoldOff - time.Millisecond)
			assert.Equal(t, "somebody", f.who(t))
			f.clock.add(time.Millisecond)
			assert.Equal(t, "unavailable", f.who(t), "at 60 s, while nothing is sent")
			f.clock.add(identityHoldOff)
			assert.Equal(t, "unavailable", f.who(t), "and after asking")

			f.admin.set(func() { f.admin.status = 0 })
			f.clock.add(identityHoldOff)
			assert.Equal(t, "somebody", f.who(t))
			assert.True(t, f.Available())
		})
	}
}

func TestNobodyIsNeverSaidOutOfSilence(t *testing.T) {
	f := newIdentitiesFixture(t)
	record := f.admin.ids[f.key]
	delete(f.admin.ids, f.key)
	require.Equal(t, "nobody", f.who(t))
	f.admin.set(func() { f.admin.status = http.StatusBadGateway; f.admin.ids[f.key] = record })
	f.clock.add(nobodyFresh)
	assert.Equal(t, "unavailable", f.who(t))
	f.clock.add(time.Hour)
	assert.Equal(t, "unavailable", f.who(t))

	// Every method says so, a key never seen included.
	errs := map[string]error{}
	_, errs["GetUserByPublicKey"] = f.GetUserByPublicKey("ACCT", userKey(t))
	_, _, errs["ResolveAPIKey"] = f.ResolveAPIKey("bbk_x")
	_, errs["HasCapability"] = f.HasCapability("ACCT", f.key, client.CapabilityAgentsManage)
	_, errs["IdentitiesByPublicKey"] = f.IdentitiesByPublicKey("ACCT", []string{f.key})
	_, errs["GetAccountByID"] = f.GetAccountByID("ACCT")
	_, errs["Services"] = f.Services("ACCT", []string{"writer"})
	for held := range 2 {
		for name, err := range errs {
			assert.ErrorIs(t, err, client.ErrIdentitiesUnavailable, "%s %d", name, held)
			assert.ErrorIs(t, err, ErrUnavailable, "%s %d", name, held)
		}
	}
	// With the server gone altogether too.
	f.admin.Close()
	f.clock.add(identityHoldOff)
	assert.Equal(t, "unavailable", f.who(t))
	f.clock.add(identityHoldOff)
	_, err := f.Services("ACCT", []string{"writer"})
	assert.ErrorIs(t, err, client.ErrIdentitiesUnavailable)
	assert.NotContains(t, err.Error(), "127.0.0.1")
}

func TestAnAnswerCountsFromWhenItWasAsked(t *testing.T) {
	f := newIdentitiesFixture(t)
	hold := make(chan struct{})
	f.admin.hold = hold
	got := make(chan string, 20)
	for range cap(got) {
		go func() { got <- f.who(t) }()
	}
	require.Eventually(t, func() bool { f.admin.mu.Lock(); defer f.admin.mu.Unlock(); return len(f.admin.asked) == 1 }, 5*time.Second, time.Millisecond)
	f.clock.add(4 * time.Second)
	f.admin.set(func() { f.admin.hold = nil })
	close(hold)
	for range cap(got) {
		assert.Equal(t, "somebody", <-got)
	}
	// Who came after the answer finds it in the cache: one request in all.
	assert.Equal(t, 1, f.admin.count(), "one request at a time per key")
	f.clock.add(identityFresh - 4*time.Second)
	assert.Equal(t, "somebody", f.who(t))
	assert.Equal(t, 1, f.admin.count(), "10 s after the question, not after the answer")
}

func TestAnAPIKeyIsAskedByItselfAndKeptByItsHash(t *testing.T) {
	f := newIdentitiesFixture(t)
	const secret = "bbk_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	id := f.admin.ids[f.key]
	id.KeyID, id.ReadOnly, id.KeyServices = "k1", true, []string{"library_service"}
	f.admin.keys[secret] = id
	for range 2 {
		key, ok, err := f.ResolveAPIKey(secret)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, client.APIKey{ID: "k1", AccountID: "ACCT", PublicKey: f.key, ReadOnly: true, Services: []string{"library_service"}}, key)
	}
	assert.Equal(t, client.ResolveRequest{APIKey: secret}, f.admin.asked[0])
	assert.Equal(t, 1, f.admin.count())
	r := f.admin.requests[0]
	assert.Empty(t, r.URL.RawQuery)
	assert.NotContains(t, fmt.Sprint(r.Header, r.URL), secret)
	assert.NotContains(t, fmt.Sprintf("%#v", f.entries), secret)
	for k := range f.entries {
		assert.NotContains(t, k.key, secret)
	}

	// Revoked: within 10 s; and what can be no key is not sent.
	f.admin.set(func() { delete(f.admin.keys, secret) })
	f.clock.add(identityFresh)
	_, ok, err := f.ResolveAPIKey(secret)
	require.NoError(t, err)
	assert.False(t, ok)
	f.admin.count()
	for _, no := range []string{"", "bbk_", "bgw_x", "x.y.z", "bbk_a b", "bbk_" + strings.Repeat("a", maxAPIKeyLength)} {
		_, ok, err := f.ResolveAPIKey(no)
		require.NoError(t, err)
		assert.False(t, ok)
	}
	assert.Zero(t, f.admin.count())

	// A 429, which an earlier admin server may answer, is about the key: it is
	// no "nobody", and the other questions go on.
	f.admin.set(func() { f.admin.status = http.StatusTooManyRequests })
	_, _, err = f.ResolveAPIKey("bbk_other")
	assert.ErrorIs(t, err, client.ErrIdentitiesUnavailable)
	assert.NotContains(t, err.Error(), "bbk_other")
	f.admin.set(func() { f.admin.status = 0 })
	assert.Equal(t, "somebody", f.who(t))
	for _, line := range f.logs.lines() {
		assert.NotContains(t, line, secret)
	}
}

func TestAnAnswerOfAnotherQuestionIsNotTaken(t *testing.T) {
	f := newIdentitiesFixture(t)
	other := userKey(t)
	answer := func(ids ...client.ResolvedIdentity) string {
		raw, err := json.Marshal(client.ResolveAnswer{Account: &client.ResolvedAccount{ID: "OTHER"}, Identities: ids})
		require.NoError(t, err)
		return string(raw)
	}
	good := f.admin.ids[f.key]
	foreign, unasked, strange := good, good, good
	foreign.AccountID = "OTHER"
	unasked.PublicKey = other
	strange.Kind = "root"
	for name, id := range map[string]client.ResolvedIdentity{"another account's": foreign, "another key's": unasked, "of no kind": strange} {
		f.admin.set(func() { f.admin.status, f.admin.body = http.StatusOK, answer(id) })
		assert.Equal(t, "nobody", f.who(t), name)
		f.clock.add(nobodyFresh)
	}
	_, err := f.GetAccountByID("ACCT")
	assert.ErrorIs(t, err, client.ErrIdentitiesUnavailable)
	f.clock.add(identityHoldOff)
	f.admin.set(func() { f.admin.body = answer(good) })
	_, _, err = f.ResolveAPIKey("bbk_x")
	assert.ErrorIs(t, err, client.ErrIdentitiesUnavailable, "an identity without a key's id")
}

func TestManyKeysAreAskedInBatchesAndTheOldestUsedGoesFirst(t *testing.T) {
	f := newIdentitiesFixture(t)
	keys := make([]string, 0, 2*identityBatch+1)
	for range cap(keys) {
		keys = append(keys, userKey(t))
	}
	_, err := f.IdentitiesByPublicKey("ACCT", append(slices.Clone(keys), keys...))
	require.NoError(t, err)
	assert.Equal(t, 3, f.admin.count())
	_, err = f.IdentitiesByPublicKey("ACCT", keys)
	require.NoError(t, err)
	assert.Zero(t, f.admin.count())

	require.Equal(t, "somebody", f.who(t))
	f.mu.Lock()
	now := f.now()
	for n := range identityEntries - 1 {
		f.keep(cacheEntry{key: cacheKey{key: fmt.Sprint(n)}, at: now})
	}
	assert.Len(t, f.entries, identityEntries)
	assert.Equal(t, identityEntries, f.used.Len())
	f.mu.Unlock()
	f.admin.count()
	require.Equal(t, "somebody", f.who(t))
	assert.Zero(t, f.admin.count(), "used last but for those kept since")
	f.mu.Lock()
	f.keep(cacheEntry{key: cacheKey{key: "one more"}, at: now})
	_, oldest := f.entries[cacheKey{key: "0"}]
	assert.False(t, oldest)
	assert.Len(t, f.entries, identityEntries)
	f.mu.Unlock()
}

// API keys that nobody has fill what is free of the cache and take nobody's
// place in it, asked once or again.
func TestMadeUpAPIKeysPushNobodyOutOfTheCache(t *testing.T) {
	f := newIdentitiesFixture(t)
	require.Equal(t, "somebody", f.who(t))
	f.mu.Lock()
	for range 2 {
		for n := range identityEntries + 10 {
			k := cacheKey{of: ofAPIKey, key: fmt.Sprint(n)}
			f.keep(cacheEntry{key: k, at: f.now()})
			f.cached(k, f.now(), false)
		}
	}
	assert.Len(t, f.entries, identityEntries)
	assert.Equal(t, identityEntries, f.used.Len())
	f.keep(cacheEntry{key: cacheKey{key: "somebody new"}, found: true, at: f.now()})
	assert.Contains(t, f.entries, cacheKey{key: "somebody new"})
	assert.Len(t, f.entries, identityEntries)
	f.mu.Unlock()
	f.admin.count()
	require.Equal(t, "somebody", f.who(t))
	assert.Zero(t, f.admin.count(), "who was known is asked for again")

	// "Nobody" is kept for a moment all the same.
	_, ok, err := f.ResolveAPIKey("bbk_nobodys")
	require.NoError(t, err)
	assert.False(t, ok)
}

// However many made-up keys come at once, the admin server is asked for a few
// at a time, and nobody else waits for them: not who is known by a token, and
// a valid key among them has its turn.
func TestMadeUpAPIKeysAreAskedAFewAtATime(t *testing.T) {
	f := newIdentitiesFixture(t)
	const valid = "bbk_somebodys"
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var out, most atomic.Int64
	admin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("bbk_")) {
			n := out.Add(1)
			defer out.Add(-1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			<-release
		}
		f.admin.ServeHTTP(w, r)
	}))
	defer admin.Close()
	defer let()
	f.admin.set(func() {
		k := f.admin.ids[f.key]
		k.KeyID = "k1"
		f.admin.keys[valid] = k
	})
	ids, err := NewIdentities(IdentitiesOptions{AdminURL: admin.URL, Client: admin.Client(), Account: "A", Token: func() (string, error) { return "own-token", nil }})
	require.NoError(t, err)
	var wg sync.WaitGroup
	var refused atomic.Int64
	for n := range 10 * askingAPIKeys {
		wg.Go(func() {
			if _, ok, err := ids.ResolveAPIKey(fmt.Sprintf("bbk_madeup%d", n)); ok || err != nil {
				refused.Add(1)
			}
		})
	}
	require.Eventually(t, func() bool { return out.Load() >= askingAPIKeys }, 5*time.Second, time.Millisecond)
	found := make(chan bool, 1)
	go func() {
		_, ok, err := ids.ResolveAPIKey(valid)
		found <- ok && err == nil
	}()
	u, err := ids.GetUserByPublicKey("ACCT", f.key)
	require.NoError(t, err)
	assert.Equal(t, f.key, u.PublicKey, "a token's identity is told meanwhile")
	let()
	wg.Wait()
	assert.True(t, <-found, "the valid key")
	assert.Zero(t, refused.Load(), "each made-up key is nobody's, and none unanswered")
	assert.EqualValues(t, askingAPIKeys, most.Load(), "questions out at once")
}

func TestASilentAdminServerIsOneLineAndOneWhenItIsBack(t *testing.T) {
	f := newIdentitiesFixture(t)
	f.admin.set(func() { f.admin.status = http.StatusBadGateway })
	for range 5 {
		assert.Equal(t, "unavailable", f.who(t))
		f.clock.add(identityHoldOff)
	}
	f.admin.set(func() { f.admin.status = 0 })
	require.Equal(t, "somebody", f.who(t))
	f.clock.add(identityFresh)
	require.Equal(t, "somebody", f.who(t))
	require.Eventually(t, func() bool { return strings.Contains(strings.Join(f.logs.lines(), "\n"), "answers again") }, 5*time.Second, time.Millisecond)
	lines := f.logs.lines()
	assert.Len(t, lines, 2, "%v", lines)
	for _, line := range lines {
		for _, no := range []string{"own-token", f.key, "127.0.0.1", "ACCT"} {
			assert.NotContains(t, line, no)
		}
		assert.Contains(t, line, resolveRoute)
	}
}
