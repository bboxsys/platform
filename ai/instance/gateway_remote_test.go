package instance

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The keys of these tests have no platform prefix, so the logger's own
// redaction cannot hide one that leaked into a line.
const (
	remoteKey  = "remote-gateway-secret-one"
	remoteKey2 = "remote-gateway-secret-two"
)

// remoteModels is a listing out of order, with kinds the assistant does
// not call, a repeat and an entry without a name.
const remoteModels = `{"object":"list","data":[
	{"id":"qwen","object":"model","owned_by":"gateway","type":"chat","model":"q"},
	{"id":"embed","object":"model","owned_by":"gateway","type":"embedding","model":"e","dimensions":1024},
	{"id":"claude","object":"model","owned_by":"gateway","type":"messages","model":"c"},
	{"id":"rerank","object":"model","owned_by":"gateway","type":"rerank","model":"r"},
	{"id":"claude","type":"chat"},
	{"id":"","type":"chat"},
	{"id":"untyped"}]}`

// remoteStandIn is a gateway that answers GET /v1/models as told.
type remoteStandIn struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	body   string
	header http.Header
	calls  int
	auth   string
	path   string
}

func newRemoteStandIn(t *testing.T) *remoteStandIn {
	t.Helper()
	s := &remoteStandIn{status: http.StatusOK, body: remoteModels}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls++
		s.auth, s.path = r.Header.Get("Authorization"), r.Method+" "+r.URL.Path
		for k, v := range s.header {
			w.Header()[k] = v
		}
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *remoteStandIn) answer(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body = status, body
}

func (s *remoteStandIn) seen() (calls int, auth, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.auth, s.path
}

func writeKeyFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway-key")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func staticKey(context.Context) (string, error) { return remoteKey, nil }

// newRemote starts a RemoteGateway that the test closes, with its log. A
// Refresh not set is an hour: the read at the start alone.
func newRemote(t *testing.T, o RemoteGatewayOptions) (*RemoteGateway, *logLines) {
	t.Helper()
	logs := &logLines{}
	o.Logger = logger.NewLogger("test", "ai").AttachPublisher(logs, "test", 1_000_000)
	if o.Refresh == 0 {
		o.Refresh = time.Hour
	}
	r, err := NewRemoteGateway(o)
	require.NoError(t, err)
	t.Cleanup(r.Close)
	return r, logs
}

func eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	require.Eventually(t, cond, 5*time.Second, 5*time.Millisecond, msg)
}

var wantRemote = []GatewayAlias{{Name: "claude", Type: GatewayMessages}, {Name: "qwen", Type: GatewayChat}}

func TestRemoteGatewayValidates(t *testing.T) {
	const good = "https://gateway.example.com/v1"
	for _, tc := range []struct {
		name string
		o    RemoteGatewayOptions
		want string
	}{
		{"no URL", RemoteGatewayOptions{Key: staticKey}, "URL is required"},
		{"no scheme", RemoteGatewayOptions{URL: "gateway.example.com/v1", Key: staticKey}, "URL must be an https URL"},
		{"another scheme", RemoteGatewayOptions{URL: "nats://gateway.example.com/v1", Key: staticKey}, "URL must be an https URL"},
		{"no host", RemoteGatewayOptions{URL: "https:///v1", Key: staticKey}, "URL must be an https URL"},
		{"a port alone", RemoteGatewayOptions{URL: "https://:9930/v1", Key: staticKey}, "URL must be an https URL"},
		{"not a URL", RemoteGatewayOptions{URL: "https://gateway.example.com/%zz/v1", Key: staticKey}, "URL must be an https URL"},
		{"http", RemoteGatewayOptions{URL: "http://gateway.example.com/v1", Key: staticKey}, "URL must be https"},
		{"http, a name like localhost", RemoteGatewayOptions{URL: "http://localhost.example.com/v1", Key: staticKey}, "URL must be https"},
		{"user info", RemoteGatewayOptions{URL: "https://u:pass@gateway.example.com/v1", Key: staticKey}, "URL must not carry"},
		{"a query", RemoteGatewayOptions{URL: good + "?k=v", Key: staticKey}, "URL must not carry"},
		{"an empty query", RemoteGatewayOptions{URL: good + "?", Key: staticKey}, "URL must not carry"},
		{"a fragment", RemoteGatewayOptions{URL: good + "#f", Key: staticKey}, "URL must not carry"},
		{"not the /v1 base", RemoteGatewayOptions{URL: "https://gateway.example.com", Key: staticKey}, "/v1 base"},
		{"no key", RemoteGatewayOptions{URL: good}, "KeyFile or RemoteGatewayOptions.Key is required"},
		{"both keys", RemoteGatewayOptions{URL: good, KeyFile: "secret-path", Key: staticKey}, "exclude each other"},
		{"a negative refresh", RemoteGatewayOptions{URL: good, Key: staticKey, Refresh: -time.Second}, "Refresh must not be negative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewRemoteGateway(tc.o)
			require.Error(t, err)
			assert.Nil(t, r)
			assert.Contains(t, err.Error(), "RemoteGatewayOptions.")
			assert.Contains(t, err.Error(), tc.want)
			for _, value := range []string{"example.com", "pass", "secret-path"} {
				assert.NotContains(t, err.Error(), value)
			}
		})
	}
	for _, u := range []string{good, good + "/", "https://gateway.example.com:9930/base/v1", "http://localhost:1/v1", "http://127.0.0.1:1/v1", "http://[::1]:1/v1"} {
		assert.NoError(t, RemoteGatewayOptions{URL: strings.TrimRight(u, "/"), Key: staticKey}.validate(), u)
	}
}

// TestRemoteGatewayDiscovers: the messages and chat aliases of the key,
// sorted, are there when NewRemoteGateway returns, asked for with the
// key as the bearer, and ModelGateway carries the options.
func TestRemoteGatewayDiscovers(t *testing.T) {
	s := newRemoteStandIn(t)
	client := &http.Client{}
	before := time.Now()
	r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1/", KeyFile: writeKeyFile(t, "\n "+remoteKey+" \n"), Alias: "claude", OfferCredentials: true, HTTPClient: client})

	assert.Equal(t, wantRemote, r.Aliases())
	calls, auth, path := s.seen()
	assert.Equal(t, 1, calls)
	assert.Equal(t, "Bearer "+remoteKey, auth)
	assert.Equal(t, "GET /v1/models", path)

	st := r.State()
	assert.False(t, st.CheckedAt.Before(before))
	st.CheckedAt = time.Time{}
	assert.Equal(t, RemoteGatewayState{URL: s.URL + "/v1", Aliases: 2}, st)

	// The caller's copy is its own.
	r.Aliases()[0].Name = "changed"
	assert.Equal(t, wantRemote, r.Aliases())

	g := r.ModelGateway()
	require.NoError(t, g.validate())
	assert.NotSame(t, g, r.ModelGateway())
	assert.Equal(t, s.URL+"/v1", g.URL)
	assert.Equal(t, "claude", g.Alias)
	assert.True(t, g.OfferCredentials)
	assert.Same(t, client, g.HTTPClient)
	assert.Nil(t, client.CheckRedirect, "the host's client is left alone")
	assert.Equal(t, wantRemote, g.More())
	tok, err := g.Token(context.Background())
	require.NoError(t, err)
	assert.Equal(t, remoteKey, tok)
	assert.Empty(t, logs.all(), "a gateway that answers is not worth a line")
}

// TestRemoteGatewayKeyFileIsReadAgain: a rotated key, written in place or
// renamed over the old one, is the next request's.
func TestRemoteGatewayKeyFileIsReadAgain(t *testing.T) {
	s := newRemoteStandIn(t)
	path := writeKeyFile(t, remoteKey)
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", KeyFile: path, Refresh: 10 * time.Millisecond})
	token := r.ModelGateway().Token

	// The two keys have the same length: the time alone tells.
	require.Len(t, remoteKey2, len(remoteKey))
	require.NoError(t, os.WriteFile(path, []byte(remoteKey2), 0o600))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(path, later, later))
	tok, err := token(context.Background())
	require.NoError(t, err)
	assert.Equal(t, remoteKey2, tok)
	eventually(t, func() bool { _, auth, _ := s.seen(); return auth == "Bearer "+remoteKey2 }, "the listing uses the new key")

	next := path + ".new"
	require.NoError(t, os.WriteFile(next, []byte(remoteKey), 0o600))
	require.NoError(t, os.Chtimes(next, later, later))
	require.NoError(t, os.Rename(next, path))
	tok, err = token(context.Background())
	require.NoError(t, err)
	assert.Equal(t, remoteKey, tok)
}

// TestRemoteGatewayKeyFileFaults: a key file that cannot be used is an
// error of the request and the state, not of the start, and one put right
// is used without a restart.
func TestRemoteGatewayKeyFileFaults(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T) string
		want string
	}{
		{"missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), remoteKey) }, "the key file could not be read"},
		{"a directory", func(t *testing.T) string { return t.TempDir() }, "the key file could not be read"},
		{"empty", func(t *testing.T) string { return writeKeyFile(t, "") }, "the key file is empty"},
		{"white space", func(t *testing.T) string { return writeKeyFile(t, " \n") }, "the key file is empty"},
		{"more than the key", func(t *testing.T) string { return writeKeyFile(t, "key = "+remoteKey) }, "the key file must hold the key and nothing else"},
		{"large", func(t *testing.T) string { return writeKeyFile(t, strings.Repeat(remoteKey, 1000)) }, "the key file is too large to hold a key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRemoteStandIn(t)
			r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", KeyFile: tc.make(t)})
			_, err := r.ModelGateway().Token(context.Background())
			assert.EqualError(t, err, tc.want)
			assert.Equal(t, tc.want, r.State().Error)
			assert.False(t, r.State().CheckedAt.IsZero())
			assert.Empty(t, r.Aliases())
			calls, _, _ := s.seen()
			assert.Zero(t, calls, "nothing is asked without a key")
			eventually(t, func() bool { return logs.count("does not answer") == 1 }, "the fault is logged")
			assert.NotContains(t, logs.all(), remoteKey)
		})
	}

	s := newRemoteStandIn(t)
	path := writeKeyFile(t, "")
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", KeyFile: path, Refresh: 10 * time.Millisecond})
	require.NoError(t, os.WriteFile(path, []byte(remoteKey), 0o600))
	eventually(t, func() bool { return len(r.Aliases()) == 2 }, "the key put right is used")
}

// TestRemoteGatewayKeyFunc: Key is asked per request, and its error never
// reaches the state or the log.
func TestRemoteGatewayKeyFunc(t *testing.T) {
	s := newRemoteStandIn(t)
	for _, tc := range []struct {
		name, key string
		err       error
	}{
		{"an error", "", errors.New("the vault said " + remoteKey)},
		{"no key", " ", nil},
		{"a key of two lines", remoteKey + "\nx", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: func(context.Context) (string, error) { return tc.key, tc.err }})
			tok, err := r.ModelGateway().Token(context.Background())
			require.Error(t, err)
			assert.Empty(t, tok)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err)
			} else {
				assert.NotContains(t, err.Error(), remoteKey)
			}
			assert.Equal(t, "the gateway key could not be read", r.State().Error)
			eventually(t, func() bool { return logs.count("does not answer") == 1 }, "the fault is logged")
			assert.NotContains(t, logs.all(), remoteKey)
		})
	}
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey})
	assert.Equal(t, wantRemote, r.Aliases())
}

// TestRemoteGatewayFailuresKeepTheList: whatever goes wrong, the last
// list stays offered, the state says why in fixed words, and the log has
// one line for the failure and one for the recovery.
func TestRemoteGatewayFailuresKeepTheList(t *testing.T) {
	const leak = `{"error":{"message":"bad key ` + remoteKey + `"}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"401", 401, leak, "the gateway refused the key (HTTP 401)"},
		{"403", 403, leak, "the gateway refused the key (HTTP 403)"},
		{"500", 500, leak, "the gateway answered HTTP 500"},
		{"not JSON", 200, "<html>" + remoteKey, "the gateway's answer is not a list of models"},
		{"no list", 200, leak, "the gateway's answer is not a list of models"},
		{"too large", 200, `{"data":[]}` + strings.Repeat(" ", maxRemoteModelsBytes), "the gateway's answer is too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRemoteStandIn(t)
			r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey, Refresh: 10 * time.Millisecond})
			require.Equal(t, wantRemote, r.Aliases())

			s.answer(tc.status, tc.body)
			eventually(t, func() bool { return r.State().Error != "" }, "the state says so")
			assert.Equal(t, tc.want, r.State().Error)
			assert.Equal(t, 2, r.State().Aliases)
			assert.Equal(t, wantRemote, r.Aliases())
			calls, _, _ := s.seen()
			eventually(t, func() bool { n, _, _ := s.seen(); return n > calls+2 }, "it asks again")

			s.answer(200, `{"data":[]}`)
			eventually(t, func() bool { return r.State().Error == "" }, "it answers again")
			assert.Empty(t, r.Aliases(), "an empty list is an answer")
			assert.Zero(t, r.State().Aliases)
			eventually(t, func() bool { return logs.count("answers again") == 1 }, "the recovery is logged")
			assert.Equal(t, 1, logs.count("does not answer"), "one line, not one per refresh")
			assert.NotContains(t, logs.all(), remoteKey)
		})
	}
}

// TestRemoteGatewayDownAtTheStart: an unreachable gateway does not fail
// the start, and its aliases appear once it is up.
func TestRemoteGatewayDownAtTheStart(t *testing.T) {
	s := newRemoteStandIn(t)
	var mu sync.Mutex
	down := true
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if down {
			return nil, errors.New("refused, " + req.Header.Get("Authorization"))
		}
		return http.DefaultTransport.RoundTrip(req)
	})}
	r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey, HTTPClient: client, Refresh: 10 * time.Millisecond})
	assert.Empty(t, r.Aliases())
	assert.Equal(t, "the gateway could not be reached", r.State().Error)

	mu.Lock()
	down = false
	mu.Unlock()
	eventually(t, func() bool { return len(r.Aliases()) == 2 }, "the aliases appear")
	assert.Empty(t, r.State().Error)
	eventually(t, func() bool { return logs.count("answers again") == 1 }, "the recovery is logged")
	assert.Equal(t, 1, logs.count("does not answer"))
	assert.NotContains(t, logs.all(), remoteKey)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRemoteGatewayFollowsNoRedirect: the key is not sent where a
// redirect points.
func TestRemoteGatewayFollowsNoRedirect(t *testing.T) {
	other, s := newRemoteStandIn(t), newRemoteStandIn(t)
	s.header = http.Header{"Location": {other.URL + "/v1/models"}}
	s.answer(http.StatusTemporaryRedirect, "")
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey})
	assert.Equal(t, "the gateway answered HTTP 307", r.State().Error)
	calls, _, _ := other.seen()
	assert.Zero(t, calls)
}

// TestRemoteGatewayCertificate: an unknown authority is named as such;
// HTTPClient's roots are the ones asked.
func TestRemoteGatewayCertificate(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(remoteModels)) }))
	t.Cleanup(s.Close)
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey})
	assert.Equal(t, "the gateway's certificate could not be verified", r.State().Error)
	r, _ = newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey, HTTPClient: s.Client()})
	assert.Equal(t, wantRemote, r.Aliases())
}

// TestRemoteGatewayClose: Close stops the refresh, any number of times
// and beside readers, and leaves the last list and the token usable.
func TestRemoteGatewayClose(t *testing.T) {
	s := newRemoteStandIn(t)
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", KeyFile: writeKeyFile(t, remoteKey), Refresh: time.Millisecond})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				r.Aliases()
				r.State()
				_, err := r.ModelGateway().Token(context.Background())
				assert.NoError(t, err)
			}
			r.Close()
		}()
	}
	wg.Wait()
	select {
	case <-r.done:
	default:
		t.Fatal("the refresh still runs after Close")
	}
	assert.Equal(t, wantRemote, r.Aliases())
	assert.Empty(t, r.State().Error)
}

// TestRemoteGatewayCloseEndsARead: Close does not wait for a gateway that
// hangs, and the read it cut short is not recorded as a failure.
func TestRemoteGatewayCloseEndsARead(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	hung := make(chan struct{})
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			rec := httptest.NewRecorder()
			_, _ = rec.WriteString(remoteModels)
			return rec.Result(), nil
		}
		close(hung)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	r, logs := newRemote(t, RemoteGatewayOptions{URL: "https://gateway.example.com/v1", Key: staticKey, HTTPClient: client, Refresh: 10 * time.Millisecond})
	select {
	case <-hung:
	case <-time.After(5 * time.Second):
		t.Fatal("no second read")
	}
	start := time.Now()
	r.Close()
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Empty(t, r.State().Error)
	assert.Zero(t, logs.count("does not answer"))
}

// TestRemoteGatewayWarnsOfAnOpenKeyFile: once per gateway, for a file its
// group or others can read.
func TestRemoteGatewayWarnsOfAnOpenKeyFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file modes")
	}
	s := newRemoteStandIn(t)
	for _, tc := range []struct {
		mode os.FileMode
		want int
	}{{0o600, 0}, {0o400, 0}, {0o640, 1}, {0o604, 1}} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			path := writeKeyFile(t, remoteKey)
			require.NoError(t, os.Chmod(path, tc.mode))
			r, logs := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", KeyFile: path})
			for range 3 {
				_, err := r.ModelGateway().Token(context.Background())
				require.NoError(t, err, "a warning, not a refusal")
			}
			// A line of the test's own marks the end of what was published.
			// The logger hands each line to the publisher in a goroutine of
			// its own, so the mark can arrive before a line written earlier:
			// the warning that is wanted is waited for as well.
			r.opts.Logger.Info("end of the test")
			eventually(t, func() bool {
				return logs.count("end of the test") == 1 && logs.count("readable by its group") >= tc.want
			}, "the log is published")
			assert.Equal(t, tc.want, logs.count("readable by its group"))
			assert.NotContains(t, logs.all(), remoteKey)
		})
	}
}

// TestGatewayOffersNothingYet: with no alias read and no usable model
// credential the resolver answers ErrNoCredential and an empty list; it
// used to panic. A host credential, or Alias, is still the default.
func TestGatewayOffersNothingYet(t *testing.T) {
	ctx := context.Background()
	for _, offer := range []bool{true, false} {
		g := &ModelGateway{URL: "https://gateway.example.com/v1", Token: staticKey, OfferCredentials: offer,
			More: func() []GatewayAlias { return nil }}
		creds := gatewayCredentials{inner: mapCreds{}, gw: g}
		for _, name := range []string{"", GatewayCredentialName, "claude"} {
			_, err := creds.Model(ctx, "A", "U", name)
			assert.ErrorIs(t, err, ai.ErrNoCredential, "%v %q", offer, name)
		}
		list, err := creds.Models(ctx, "A", "U")
		require.NoError(t, err)
		assert.Empty(t, list)
	}

	g := &ModelGateway{URL: "https://gateway.example.com/v1", Token: staticKey, OfferCredentials: true}
	creds := gatewayCredentials{inner: mapCreds{models: []ai.Credential{{Name: "vault", Provider: ai.ProviderAnthropic}}}, gw: g}
	c, err := creds.Model(ctx, "A", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "vault", c.Name)
	g.Alias = "claude"
	c, err = creds.Model(ctx, "A", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "claude", c.Name)
}
