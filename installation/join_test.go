package installation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAdmin answers the routes of a service process over TLS. next says what
// the next request gets in place of its answer: a status, or 0 for the
// answer.
type fakeAdmin struct {
	*httptest.Server
	t       *testing.T
	account nkeys.KeyPair
	id      string
	service *user.Service

	mu       sync.Mutex
	next     []int
	always   int
	life     time.Duration
	requests []string
	proofs   map[string]bool
	reports  []client.ServiceReport
}

func newFakeAdmin(t *testing.T) *fakeAdmin {
	t.Helper()
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	id, err := account.PublicKey()
	require.NoError(t, err)
	service, err := user.NewService(&user.UserConfig{AccountID: id, Name: "library"}, account)
	require.NoError(t, err)
	f := &fakeAdmin{t: t, account: account, id: id, service: service, life: 24 * time.Hour, proofs: map[string]bool{}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAdmin) set(change func()) { f.mu.Lock(); change(); f.mu.Unlock() }

func (f *fakeAdmin) asked(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == path {
			n++
		}
	}
	return n
}

func (f *fakeAdmin) jwt(expires time.Time) string {
	token, err := f.service.IssueToken(f.account, user.ServiceProcessPermissions(nil, f.service.PublicKey, "library"), expires)
	if err != nil {
		panic(err)
	}
	return token
}

func (f *fakeAdmin) credentials(life time.Duration) client.ServiceCredentials {
	expires := time.Now().Add(life).Truncate(time.Second).UTC()
	return client.ServiceCredentials{Service: "library", AccountID: f.id, PublicKey: f.service.PublicKey, Seed: f.service.Seed, JWT: f.jwt(expires), JWTExpiresAt: expires}
}

func (f *fakeAdmin) configuration() client.ServiceConfiguration {
	return client.ServiceConfiguration{Process: "library", AdminURL: f.URL, AdminAccount: f.id, Services: []client.ServiceCredentials{f.credentials(24 * time.Hour)}}
}

func (f *fakeAdmin) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.URL.Path)
	status := f.always
	if len(f.next) > 0 {
		status, f.next = f.next[0], f.next[1:]
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"no"}`))
		return
	}
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case pairPath, signInPath:
		answer(f.configuration())
	case renewPath:
		var in client.ServiceRenewRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error(err)
		}
		sig, _ := base64.RawURLEncoding.DecodeString(in.Signature)
		key, err := nkeys.FromPublicKey(in.PublicKey)
		if err != nil || key.Verify(client.RenewProofMessage(in.PublicKey, in.At), sig) != nil || f.proofs[in.Signature] ||
			r.Header.Get("Authorization") != "" || r.Header.Get("X-Blackbox-AccountID") != f.id {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.proofs[in.Signature] = true
		expires := time.Now().Add(f.life).Truncate(time.Second).UTC()
		out := client.ServiceRenewResponse{JWT: f.jwt(expires), JWTExpiresAt: expires, Capabilities: []string{"identities.resolve"}}
		if in.Certificate {
			out.Certificate, out.PrivateKey = "a certificate", "its key"
		}
		answer(out)
	case statusPath:
		var in client.ServiceReport
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			f.t.Error(err)
		}
		f.reports = append(f.reports, in)
		answer(client.ServiceReportAnswer{Product: json.RawMessage(`{"seen":true}`)})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// lines captures what a logger publishes.
type lines struct {
	mu   sync.Mutex
	list []string
	key  string
}

func (l *lines) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, string(data))
	return nil
}
func (l *lines) IsConnected() bool { return true }
func (l *lines) PublicKey() string { return l.key }
func (l *lines) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.list, "\n")
}
func (l *lines) count(s string) int { return strings.Count(l.all(), s) }

func newLines(t *testing.T) (*logger.Logger, *lines) {
	t.Helper()
	kp, err := nkeys.CreateUser()
	require.NoError(t, err)
	key, err := kp.PublicKey()
	require.NoError(t, err)
	l := &lines{key: key}
	return logger.NewLogger("unit_testing", "installation").AttachPublisher(l, "installation", 0), l
}

func quickJoin(t *testing.T) {
	first, last := joinFirstWait, joinLastWait
	joinFirstWait, joinLastWait = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { joinFirstWait, joinLastWait = first, last })
}

func pairingToken(adminURL, process string) string {
	raw, _ := json.Marshal(map[string]string{"u": adminURL, "p": process, "s": "the-secret-of-a-token"})
	return serviceTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

func TestPairWritesAFileOfItsOwnersAlone(t *testing.T) {
	f := newFakeAdmin(t)
	file := filepath.Join(t.TempDir(), "service", "credentials.json")
	token := pairingToken(f.URL, "library")
	process, err := PairingTokenProcess(token)
	require.NoError(t, err)
	assert.Equal(t, "library", process)
	got, err := Pair(t.Context(), token+"\n", "library.example.com", file, f.Client())
	require.NoError(t, err)
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(file))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
	read, err := ReadConfiguration(file)
	require.NoError(t, err)
	assert.Equal(t, got, read)
	entries, err := os.ReadDir(filepath.Dir(file))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing is left beside it")
}

func TestAPairingThatCannotBeKeptSpendsNoToken(t *testing.T) {
	f := newFakeAdmin(t)
	blocked := filepath.Join(t.TempDir(), "a-file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, err := Pair(t.Context(), pairingToken(f.URL, "library"), "h", filepath.Join(blocked, "credentials.json"), f.Client())
	require.Error(t, err)
	assert.Zero(t, f.asked(pairPath))
}

func TestAPairingThatFailsLeavesTheFileAndQuotesNoToken(t *testing.T) {
	f := newFakeAdmin(t)
	file := filepath.Join(t.TempDir(), "credentials.json")
	require.NoError(t, os.WriteFile(file, []byte("as it was"), 0o600))
	redirects := httptest.NewTLSServer(http.RedirectHandler(f.URL+pairPath, http.StatusTemporaryRedirect))
	defer redirects.Close()
	for name, c := range map[string]struct {
		token   string
		status  int
		refused bool
	}{
		"refused":           {pairingToken(f.URL, "library"), http.StatusUnauthorized, true},
		"not now":           {pairingToken(f.URL, "library"), http.StatusServiceUnavailable, false},
		"another process's": {pairingToken(f.URL, "gate"), 0, false},
		"no HTTPS":          {pairingToken(strings.Replace(f.URL, "https", "http", 1), "library"), 0, false},
		"a redirect":        {pairingToken(redirects.URL, "library"), 0, false},
		"an agent's token":  {"bbp1.eyJ1IjoiIn0", 0, false},
		"a damaged token":   {serviceTokenPrefix + "%%", 0, false},
	} {
		f.set(func() { f.always = c.status })
		_, err := Pair(t.Context(), c.token, "h", file, f.Client())
		require.Error(t, err, name)
		assert.Equal(t, c.refused, errors.Is(err, ErrRefused), name)
		assert.NotContains(t, err.Error(), c.token, name)
		assert.NotContains(t, err.Error(), "the-secret", name)
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, "as it was", string(raw), name)
		entries, _ := os.ReadDir(filepath.Dir(file))
		assert.Len(t, entries, 1, name)
	}
}

func TestAPairedProcessJoinsOnceTheAdminServerHasAnswered(t *testing.T) {
	quickJoin(t)
	f := newFakeAdmin(t)
	log, said := newLines(t)
	file := filepath.Join(t.TempDir(), "credentials.json")
	f.set(func() { f.next = []int{503, 503, 502, 401, 401} })
	done := make(chan *client.ServiceConfiguration, 1)
	go func() {
		c, err := Join(t.Context(), JoinOptions{Process: "library", File: file, Client: f.Client(), Log: log})
		assert.NoError(t, err)
		done <- c
	}()
	// Not paired yet, then another process's file, then its own.
	require.Eventually(t, func() bool { return said.count(`"why":"not paired"`) == 1 }, 5*time.Second, time.Millisecond)
	stored := f.configuration()
	stored.Process = "gate"
	require.NoError(t, WriteConfiguration(file, &stored))
	time.Sleep(50 * time.Millisecond)
	assert.Zero(t, f.asked(renewPath), "another process's identity is not used")
	stored.Process = "library"
	stored.Services[0].JWT, stored.Services[0].JWTExpiresAt = "expired", time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, WriteConfiguration(file, &stored))
	c := <-done
	require.NotNil(t, c)
	assert.NotEqual(t, "expired", c.Services[0].JWT)
	assert.True(t, c.Services[0].JWTExpiresAt.After(time.Now()))
	assert.Equal(t, []string{"identities.resolve"}, c.Services[0].Capabilities)
	assert.Equal(t, "a certificate", c.Certificate)
	assert.Equal(t, 6, f.asked(renewPath))
	// The logger publishes each line on a goroutine of its own, in no order:
	// every one of them is waited for before any is counted.
	whys := []string{waitNotPaired, waitNotNow, waitNoAnswer, waitRefused}
	require.Eventually(t, func() bool {
		for _, why := range whys {
			if said.count(`"why":"`+why+`"`) == 0 {
				return false
			}
		}
		return said.count(`"message":"installation: joined"`) > 0
	}, 5*time.Second, time.Millisecond)
	for _, why := range whys {
		assert.Equal(t, 1, said.count(`"why":"`+why+`"`), "%s is said once", why)
	}
	assert.Equal(t, 1, said.count(`"message":"installation: joined"`))
	unchanged, err := ReadConfiguration(file)
	require.NoError(t, err)
	assert.Equal(t, "expired", unchanged.Services[0].JWT, "the file is the caller's to write")
	assert.NotContains(t, said.all(), f.service.Seed)
	assert.NotContains(t, said.all(), c.Services[0].JWT)
}

func TestAPodSignsInAgainUntilItIsAnswered(t *testing.T) {
	quickJoin(t)
	f := newFakeAdmin(t)
	log, said := newLines(t)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a-pods-token\n"), 0o600))
	f.set(func() { f.next = []int{503, 401} })
	c, err := Join(t.Context(), JoinOptions{Process: "library", AdminURL: f.URL, TokenFile: token, Client: f.Client(), Log: log})
	require.NoError(t, err)
	assert.Equal(t, f.service.PublicKey, c.Services[0].PublicKey)
	assert.Equal(t, 3, f.asked(signInPath))
	assert.NotContains(t, said.all(), "a-pods-token")

	// What signs it in as another process is not used.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	_, err = Join(ctx, JoinOptions{Process: "gate", AdminURL: f.URL, TokenFile: token, Client: f.Client()})
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestAJoinThatNoTryCanHelpEndsAtOnce(t *testing.T) {
	for _, o := range []JoinOptions{
		{}, {Process: "library"}, {Process: "library", File: "a", TokenFile: "b"}, {File: "a"},
	} {
		_, err := Join(t.Context(), o)
		assert.Error(t, err)
	}
}
