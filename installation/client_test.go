package installation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ownToken    = "own-token-of-the-process"
	personToken = "bearer-of-a-person"
	account     = "AACCOUNT"
)

func options(srv *httptest.Server) ClientOptions {
	return ClientOptions{BaseURL: srv.URL, Token: func() (string, error) { return ownToken, nil }, Account: account, Client: srv.Client()}
}

// TestSendWhoAsks: the process's own token with its own account, a person's
// bearer in place of it and never both, or none at all.
func TestSendWhoAsks(t *testing.T) {
	var got *http.Request
	var body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got, body = r, string(raw)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	for name, c := range map[string]struct {
		call            Call
		bearer, account string
	}{
		"its own":                {Call{}, "Bearer " + ownToken, account},
		"its own, whatever else": {Call{Account: "AOTHER"}, "Bearer " + ownToken, account},
		"a person's":             {Call{Bearer: personToken, Account: "APERSON"}, "Bearer " + personToken, "APERSON"},
		"a person's, no account": {Call{Bearer: personToken}, "Bearer " + personToken, ""},
		"open":                   {Call{Open: true, Account: "ARENEW"}, "", "ARENEW"},
		"open, never a bearer":   {Call{Open: true, Bearer: personToken}, "", ""},
	} {
		c.call.Method, c.call.Path = http.MethodPost, "/api/v1/things/{name}/{other}"
		c.call.Vars = map[string]string{"name": "a/b?c#d", "other": "é ü"}
		c.call.Query = url.Values{"limit": {"1"}}
		c.call.Body = map[string]int{"n": 1}
		a, err := Send(context.Background(), options(srv), c.call)
		require.NoError(t, err, name)
		assert.Equal(t, http.StatusOK, a.Status, name)
		assert.Equal(t, []string{c.bearer}, append(got.Header["Authorization"], make([]string, 1-len(got.Header["Authorization"]))...), name)
		assert.Equal(t, c.account, got.Header.Get(accountHeader), name)
		assert.Equal(t, "/api/v1/things/a%2Fb%3Fc%23d/%C3%A9%20%C3%BC", got.URL.EscapedPath(), name)
		assert.Equal(t, "limit=1", got.URL.RawQuery, name)
		assert.JSONEq(t, `{"n":1}`, body, name)
		var v struct{ OK bool }
		require.NoError(t, a.Decode(&v))
		assert.True(t, v.OK)
	}
}

// TestSendWhatIsAnAnswer: every status below 500 is one, a redirect
// included, but a refusal of the process's own token; everything else is
// silence.
func TestSendWhatIsAnAnswer(t *testing.T) {
	status, elsewhere := 0, 0
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	defer other.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status/100 == 3 {
			w.Header().Set("Location", other.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<html>secret-body"))
	}))
	defer srv.Close()
	call := Call{Method: http.MethodGet, Path: "/api/v1/things/{name}", Vars: map[string]string{"name": "secret-name"}}
	for _, status = range []int{200, 204, 302, 307, 400, 404, 409, 413, 429} {
		a, err := Send(context.Background(), options(srv), call)
		require.NoError(t, err, status)
		assert.Equal(t, status, a.Status)
	}
	a, err := Send(context.Background(), options(srv), call)
	require.NoError(t, err)
	err = a.Decode(&struct{}{})
	assert.ErrorIs(t, err, ErrUnavailable, "an answer that does not decode")
	assert.NotContains(t, err.Error(), "secret")

	for _, status = range []int{500, 501, 502, 503, 504} {
		_, err := Send(context.Background(), options(srv), call)
		assert.ErrorIs(t, err, ErrUnavailable, status)
		assert.NotContains(t, err.Error(), "secret")
		assert.Contains(t, err.Error(), "GET /api/v1/things/{name}")
	}
	for _, status = range []int{401, 403} {
		_, err := Send(context.Background(), options(srv), call)
		assert.ErrorIs(t, err, ErrUnavailable, status)
		var refused *RefusedError
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, RefusedError{Route: "GET /api/v1/things/{name}", Status: status}, *refused)
		// A person's refusal is the person's, and a proof's the proof's.
		for _, c := range []Call{{Bearer: personToken}, {Open: true}} {
			c.Method, c.Path = http.MethodGet, "/x"
			a, err := Send(context.Background(), options(srv), c)
			require.NoError(t, err)
			assert.Equal(t, status, a.Status)
		}
	}
	assert.Zero(t, elsewhere, "no redirect is followed")
}

// TestSendIsBounded: in time and in size, and an error quotes neither the
// address nor anything of the request.
func TestSendIsBounded(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", 100)))
	}))
	defer srv.Close()
	defer close(release)
	quiet := func(err error) {
		t.Helper()
		require.ErrorIs(t, err, ErrUnavailable)
		for _, s := range []string{"127.0.0.1", "https://", ownToken, "secret"} {
			assert.NotContains(t, err.Error(), s)
		}
	}
	query := url.Values{"q": {"secret"}}
	a, err := Send(context.Background(), options(srv), Call{Method: http.MethodGet, Path: "/", MaxAnswer: 100, Query: query})
	require.NoError(t, err)
	assert.Len(t, a.Body, 100)
	_, err = Send(context.Background(), options(srv), Call{Method: http.MethodGet, Path: "/", MaxAnswer: 99, Query: query})
	quiet(err)
	_, err = Send(context.Background(), options(srv), Call{Method: http.MethodGet, Path: "/slow", Timeout: 20 * time.Millisecond, Query: query})
	quiet(err)
	assert.NotErrorIs(t, err, context.DeadlineExceeded, "the call's own bound is no end of the caller's context")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err = Send(ctx, options(srv), Call{Method: http.MethodGet, Path: "/slow", Query: query})
	quiet(err)
	assert.ErrorIs(t, err, context.Canceled)

	gone := httptest.NewTLSServer(http.NotFoundHandler())
	o := options(gone)
	gone.Close()
	_, err = Send(context.Background(), o, Call{Method: http.MethodGet, Path: "/", Query: query})
	quiet(err)
	// A server this process does not trust.
	untrusting := options(srv)
	untrusting.Client = nil
	_, err = Send(context.Background(), untrusting, Call{Method: http.MethodGet, Path: "/", Query: query})
	quiet(err)
	// No token, no request.
	for _, token := range []func() (string, error){nil, func() (string, error) { return "", nil }, func() (string, error) { return "", errors.New("secret") }} {
		o := options(srv)
		o.Token = token
		_, err = Send(context.Background(), o, Call{Method: http.MethodGet, Path: "/"})
		quiet(err)
	}
}

// TestSendRefusesAnAddress: HTTPS alone, and a value of a path is one
// segment or no request is made.
func TestSendRefusesAnAddress(t *testing.T) {
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent++ }))
	defer srv.Close()
	o := options(srv)
	for _, base := range []string{srv.URL, "", "admin.example.com", "//admin.example.com", "https://", "https://user:pw@admin.example.com", "https://admin.example.com?a=b", "https://admin.example.com#a"} {
		o.BaseURL = base
		_, err := Send(context.Background(), o, Call{Method: http.MethodGet, Path: "/"})
		require.Error(t, err, base)
		assert.NotErrorIs(t, err, ErrUnavailable, base)
		assert.NotContains(t, err.Error(), "pw", base)
	}
	o.BaseURL = "https://admin.example.com"
	for _, c := range []Call{{Path: "things"}, {Path: "/a?b=c"}, {Path: "/a#b"}, {Path: "/a/{name}"},
		{Path: "/a/{name}", Vars: map[string]string{"name": ".."}}, {Path: "/a/{name}", Vars: map[string]string{"name": "."}},
		{Path: "/a", Body: func() {}}} {
		c.Method = http.MethodGet
		_, err := Send(context.Background(), o, c)
		require.Error(t, err, c.Path)
		assert.NotErrorIs(t, err, ErrUnavailable, c.Path)
	}
	assert.Zero(t, sent)
}

// TestTheClientLinksNoAdminServer: a process beside the admin server does
// not carry it, nor its store.
func TestTheClientLinksNoAdminServer(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	require.NoError(t, err)
	deps := strings.Fields(string(out))
	assert.Contains(t, deps, "github.com/bboxsys/platform/admin/client")
	for _, d := range []string{"github.com/bboxsys/platform/admin", "github.com/bboxsys/platform/ai/gateway", "github.com/bboxsys/store", "github.com/dgraph-io/badger/v4"} {
		assert.NotContains(t, deps, d)
	}
}
