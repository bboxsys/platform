package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyServer stands in for the admin server's upstream keys.
type keyServer struct {
	*httptest.Server
	mu      sync.Mutex
	key     string
	expires time.Time
	// answer, when set, is given in place of the key.
	answer func(w http.ResponseWriter)
	asked  int
	sent   []string // what a PUT brought
	hold   chan struct{}
}

func newKeyServer(t *testing.T) *keyServer {
	t.Helper()
	s := &keyServer{key: "sk-first"}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked++
		key, expires, answer, hold := s.key, s.expires, s.answer, s.hold
		if r.Method == http.MethodPut {
			raw, _ := io.ReadAll(r.Body)
			s.sent = append(s.sent, string(raw))
		}
		s.mu.Unlock()
		if hold != nil {
			<-hold
		}
		switch {
		case answer != nil:
			answer(w)
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusNoContent)
		default:
			_ = json.NewEncoder(w).Encode(admin.UpstreamKey{Name: strings.TrimPrefix(r.URL.Path, "/api/v1/ai/upstream-keys/"), Key: key, ExpiresAt: expires})
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *keyServer) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

func (s *keyServer) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.asked }

func status(code int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(code); _, _ = io.WriteString(w, body) }
}

// keysClock is the clock of a RemoteKeys under test.
type keysClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *keysClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *keysClock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

func newRemoteKeysTest(t *testing.T) (*RemoteKeys, *keyServer, *keysClock, *logCapture) {
	t.Helper()
	s, c, logs := newKeyServer(t), &keysClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, &logCapture{}
	l := logger.NewLogger("unit_testing", "gateway")
	l.AttachPublisher(logs, "gateway", 1_000_000)
	k := NewRemoteKeys(RemoteKeysOptions{Now: c.now, Log: l, RemoteOptions: RemoteOptions{BaseURL: s.URL, Client: s.Client(), Account: "A",
		Token: func() (string, error) { return "the-gateways-own-bearer", nil }}})
	return k, s, c, logs
}

func TestAKeyIsAskedForAgainAfterAMinute(t *testing.T) {
	k, s, c, _ := newRemoteKeysTest(t)
	key := func() string {
		t.Helper()
		v, err := k.Key(context.Background(), "openrouter")
		require.NoError(t, err)
		return v
	}
	assert.Equal(t, "sk-first", key())
	s.set(func() { s.key = "sk-second" })
	c.add(59 * time.Second)
	assert.Equal(t, "sk-first", key())
	assert.Equal(t, 1, s.count())
	c.add(time.Second)
	assert.Equal(t, "sk-second", key(), "a key entered in the console is used within a minute")
	assert.Equal(t, 2, s.count())
}

func TestAKeyInHandServesAQuarterOfAnHourWhileTheAdminServerIsSilent(t *testing.T) {
	for name, silence := range map[string]func(http.ResponseWriter){
		"a 502":                     status(http.StatusBadGateway, ""),
		"a refusal of the bearer":   status(http.StatusUnauthorized, `{"error":"no"}`),
		"a capability not there":    status(http.StatusForbidden, `{"error":"no"}`),
		"a redirect":                func(w http.ResponseWriter) { w.Header().Set("Location", "https://example.com/"); w.WriteHeader(302) },
		"no JSON":                   status(http.StatusOK, "<html>"),
		"another credential's":      status(http.StatusOK, `{"name":"other","key":"sk-other"}`),
		"a route that is not there": status(http.StatusNotFound, "404 page not found"),
		"a line that breaks":        func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			k, s, c, logs := newRemoteKeysTest(t)
			_, err := k.Key(context.Background(), "openrouter")
			require.NoError(t, err)
			s.set(func() { s.answer = silence })
			c.add(time.Minute)
			for range 5 {
				v, err := k.Key(context.Background(), "openrouter")
				require.NoError(t, err)
				assert.Equal(t, "sk-first", v)
			}
			// The transport itself asks once more on a connection that broke.
			assert.LessOrEqual(t, s.count(), 3, "one request, and then a pause: a call does not wait each time")
			_, err = k.Key(context.Background(), "never-had")
			require.ErrorIs(t, err, ErrKeysUnavailable)
			assert.NotErrorIs(t, err, ErrNoKey)
			assert.NotContains(t, err.Error(), s.URL)

			c.add(14*time.Minute - time.Second)
			v, err := k.Key(context.Background(), "openrouter")
			require.NoError(t, err)
			assert.Equal(t, "sk-first", v)
			c.add(time.Second)
			_, err = k.Key(context.Background(), "openrouter")
			require.ErrorIs(t, err, ErrKeysUnavailable, "15 minutes old")

			s.set(func() { s.answer = nil })
			c.add(remoteKeyPause)
			v, err = k.Key(context.Background(), "openrouter")
			require.NoError(t, err)
			assert.Equal(t, "sk-first", v)
			require.Eventually(t, func() bool { return strings.Contains(logs.all(), "can be read again") }, 5*time.Second, 5*time.Millisecond)
			assert.Equal(t, 1, strings.Count(logs.all(), "cannot be read"), "one line when it begins")
			for _, secret := range []string{"sk-", "own-bearer", s.URL} {
				assert.NotContains(t, logs.all(), secret)
			}
		})
	}
}

func TestAnAnswerThatThereIsNoKeyCountsAtOnce(t *testing.T) {
	for want, answer := range map[error]func(http.ResponseWriter){
		ErrNoKey:   status(http.StatusNotFound, `{"error":"no key"}`),
		ErrKeyType: status(http.StatusConflict, `{"error":"not an upstream key"}`),
	} {
		k, s, c, _ := newRemoteKeysTest(t)
		_, err := k.Key(context.Background(), "openrouter")
		require.NoError(t, err)
		s.set(func() { s.answer = answer })
		c.add(time.Minute)
		_, err = k.Key(context.Background(), "openrouter")
		require.ErrorIs(t, err, want)
		// Silent after that, the key before does not come back.
		s.set(func() { s.answer = status(http.StatusBadGateway, "") })
		_, err = k.Key(context.Background(), "openrouter")
		require.ErrorIs(t, err, ErrKeysUnavailable)
	}
}

func TestAMintedKeyIsNotUsedInItsLastMinute(t *testing.T) {
	k, s, c, _ := newRemoteKeysTest(t)
	s.set(func() { s.expires = c.now().Add(90 * time.Second) })
	_, err := k.Key(context.Background(), "minted")
	require.NoError(t, err)
	c.add(29 * time.Second)
	_, err = k.Key(context.Background(), "minted")
	require.NoError(t, err)
	assert.Equal(t, 1, s.count())
	c.add(time.Second)
	s.set(func() { s.key, s.expires = "sk-next", c.now().Add(time.Hour) })
	v, err := k.Key(context.Background(), "minted")
	require.NoError(t, err)
	assert.Equal(t, "sk-next", v)

	// A silent admin server does not lengthen its life.
	s.set(func() { s.expires = c.now().Add(3 * time.Minute) })
	c.add(time.Minute)
	_, err = k.Key(context.Background(), "minted")
	require.NoError(t, err)
	s.set(func() { s.answer = status(http.StatusBadGateway, "") })
	c.add(61 * time.Second)
	_, err = k.Key(context.Background(), "minted")
	assert.ErrorIs(t, err, ErrKeysUnavailable)
}

func TestCallsThatWaitForAKeyShareOneRequest(t *testing.T) {
	k, s, _, _ := newRemoteKeysTest(t)
	hold := make(chan struct{})
	s.set(func() { s.hold = hold })
	// The first who asks leaves: its request serves the others.
	ctx, leave := context.WithCancel(context.Background())
	gone := make(chan error, 1)
	go func() { _, err := k.Key(ctx, "openrouter"); gone <- err }()
	require.Eventually(t, func() bool { return s.count() == 1 }, 5*time.Second, time.Millisecond)
	leave()
	require.ErrorIs(t, <-gone, ErrKeysUnavailable)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			v, err := k.Key(context.Background(), "openrouter")
			assert.NoError(t, err)
			assert.Equal(t, "sk-first", v)
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(hold)
	wg.Wait()
	assert.Equal(t, 1, s.count())
}

func TestAnImportOvertakesARequestUnderWay(t *testing.T) {
	k, s, _, _ := newRemoteKeysTest(t)
	hold := make(chan struct{})
	s.set(func() { s.hold = hold })
	old := make(chan string, 1)
	go func() { v, _ := k.Key(context.Background(), "openrouter"); old <- v }()
	require.Eventually(t, func() bool { return s.count() == 1 }, 5*time.Second, time.Millisecond)
	s.set(func() { s.hold = nil })
	require.NoError(t, k.Import(context.Background(), "openrouter", "sk-imported"))
	s.set(func() { s.key = "sk-imported" })
	close(hold)
	assert.Equal(t, "sk-first", <-old)
	v, err := k.Key(context.Background(), "openrouter")
	require.NoError(t, err)
	assert.Equal(t, "sk-imported", v, "the answer from before the import is not kept")
	assert.Equal(t, []string{`{"key":"sk-imported"}`}, s.sent)

	s.set(func() { s.answer = status(http.StatusServiceUnavailable, "") })
	err = k.Import(context.Background(), "openrouter", "sk-third")
	require.ErrorIs(t, err, ErrKeysUnavailable)
	assert.NotContains(t, err.Error(), "sk-third")
}

// A gateway whose keys come over the network calls its provider with them.
func TestAGatewayCallsWithAKeyFromTheNetwork(t *testing.T) {
	s := newKeyServer(t)
	s.set(func() { s.key = upstreamKey })
	f := newFixture(t, func(o *Options) {
		o.Keys = NewRemoteKeys(RemoteKeysOptions{RemoteOptions: RemoteOptions{BaseURL: s.URL, Client: s.Client(), Account: "A", Token: func() (string, error) { return "t", nil }}})
	})
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "one"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	_, auth := f.up.last()
	assert.Equal(t, "Bearer "+upstreamKey, auth)
	f.noLeak(t, r.body)
}

type answerWith func(*http.Request) *http.Response

func (f answerWith) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// TestAKeyNobodyAsksForAgainLeavesTheMemory: a key is in the memory of the
// process no longer than it may be used, though no call ever comes for it.
func TestAKeyNobodyAsksForAgainLeavesTheMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		expires := map[string]time.Time{"minted": time.Now().Add(5 * time.Minute)}
		k := NewRemoteKeys(RemoteKeysOptions{RemoteOptions: RemoteOptions{
			BaseURL: "https://admin.example.com", Account: "A", Token: func() (string, error) { return "bearer", nil },
			Client: &http.Client{Transport: answerWith(func(r *http.Request) *http.Response {
				name := strings.TrimPrefix(r.URL.Path, "/api/v1/ai/upstream-keys/")
				raw, _ := json.Marshal(admin.UpstreamKey{Name: name, Key: "sk-" + name, ExpiresAt: expires[name]})
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}
			})},
		}})
		inMemory := func(name string) string {
			k.mu.Lock()
			defer k.mu.Unlock()
			return k.entries[name].key
		}
		ask := func(name string) {
			t.Helper()
			key, err := k.Key(context.Background(), name)
			require.NoError(t, err)
			assert.Equal(t, "sk-"+name, key)
		}
		ask("stored")
		ask("minted")
		time.Sleep(4*time.Minute - time.Second)
		assert.Equal(t, "sk-minted", inMemory("minted"))
		time.Sleep(2 * time.Second)
		assert.Empty(t, inMemory("minted"), "gone with the last minute of its life")
		ask("stored") // asked again: its time begins anew
		time.Sleep(remoteKeyStale - time.Second)
		assert.Equal(t, "sk-stored", inMemory("stored"))
		time.Sleep(2 * time.Second)
		assert.Empty(t, inMemory("stored"))
		ask("stored")
	})
}
