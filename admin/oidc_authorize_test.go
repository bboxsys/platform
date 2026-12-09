package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeIdP puts a provider for issuer in the admin's cache, so that no
// discovery request leaves the test.
func fakeIdP(as *AdminServer, issuer string) {
	p := (&oidc.ProviderConfig{
		IssuerURL: issuer,
		AuthURL:   issuer + "/authorize",
		TokenURL:  issuer + "/token",
		JWKSURL:   issuer + "/keys",
	}).NewProvider(context.Background())
	as.oidc.mu.Lock()
	as.oidc.cache[issuer] = p
	as.oidc.mu.Unlock()
}

// TestAuthorizeTakesTheInvitationInTheBody: the POST authorize
// routes of Google and of an OIDC connection take the invitation token
// and the return path in the body, bind them to the state and answer the
// identity provider's URL, which holds no invitation token; the GET forms
// are retired and answer 410, whatever their query.
func TestAuthorizeTakesTheInvitationInTheBody(t *testing.T) {
	f := newVaultFixture(t)
	const issuer = "https://idp.example.com"
	const invite = "inv-0120-made-up-invitation-token"
	fakeIdP(f.as, issuer)
	fakeIdP(f.as, user.GoogleIssuerURL)
	conn := user.NewOIDCConnection(f.tenant, "acme", issuer, "client-id", "client-secret", "https://console.example.com/api/v1/oidc/acme/callback")
	require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))

	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}
	// started reads the answer's URL and the state it carries.
	started := func(rr *httptest.ResponseRecorder) (*url.URL, *user.OAuthState) {
		t.Helper()
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
		var body map[string]string
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
		assert.Len(t, body, 1, "the answer is the URL alone")
		u, err := url.Parse(body["url"])
		require.NoError(t, err)
		assert.NotContains(t, body["url"], invite)
		st, err := f.as.Store().GetOAuthState(u.Query().Get("state"))
		require.NoError(t, err)
		return u, st
	}

	t.Run("oidc", func(t *testing.T) {
		u, st := started(post("/api/v1/oidc/acme/authorize", `{"invite_token":"`+invite+`","return_to":"/invite/done"}`))
		assert.Equal(t, "idp.example.com", u.Host)
		assert.Equal(t, "client-id", u.Query().Get("client_id"))
		assert.Equal(t, invite, st.InviteToken)
		assert.Equal(t, "/invite/done", st.RedirectURI)
		assert.Equal(t, f.tenant, st.AccountID)

		_, st = started(post("/api/v1/oidc/acme/authorize", ""))
		assert.Empty(t, st.InviteToken, "a sign-in without an invitation")
		assert.Equal(t, "/", st.RedirectURI)
		_, st = started(post("/api/v1/oidc/acme/authorize", `{"return_to":"//elsewhere.example.com"}`))
		assert.Equal(t, "/", st.RedirectURI, "same origin only")
		// Browsers drop tabs and line breaks from a URL and read a
		// backslash as a slash: none of these may leave the origin.
		for _, rt := range []string{"/\t/elsewhere.example.com/x", "/\n/elsewhere.example.com", "/\r\n/elsewhere.example.com",
			"/\\elsewhere.example.com", "/a\\b", "/ /elsewhere.example.com", "/%2F/elsewhere.example.com", "/x\u0000y",
			"https://elsewhere.example.com/", "/x#y", "\t//elsewhere.example.com"} {
			body, err := json.Marshal(map[string]string{"return_to": rt})
			require.NoError(t, err)
			_, st = started(post("/api/v1/oidc/acme/authorize", string(body)))
			assert.Equal(t, "/", st.RedirectURI, "%q", rt)
		}
		_, st = started(post("/api/v1/oidc/acme/authorize", `{"return_to":"/invite/done?step=2"}`))
		assert.Equal(t, "/invite/done?step=2", st.RedirectURI)

		rr := post("/api/v1/oidc/acme/authorize", `{"invite_token":`)
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		rr = post("/api/v1/oidc/acme/authorize", `{"invite_token":"`+strings.Repeat("a", authorizeBodyLimit)+`"}`)
		assert.Equal(t, http.StatusBadRequest, rr.Code, "at most authorizeBodyLimit")
		rr = post("/api/v1/oidc/nobody/authorize", `{}`)
		assert.Equal(t, http.StatusNotFound, rr.Code)
		assert.JSONEq(t, `{"error":"unknown or disabled oidc connection"}`, rr.Body.String())

		// The GET form is retired: 410 for a known connection or not,
		// with an invitation or without, and no redirect.
		for _, path := range []string{"/api/v1/oidc/acme/authorize?invite_token=" + invite + "&return_to=/invite/done",
			"/api/v1/oidc/acme/authorize", "/api/v1/oidc/nobody/authorize?invite_token=" + invite} {
			rr = get(path)
			assert.Equal(t, http.StatusGone, rr.Code, path)
			assert.JSONEq(t, `{"error":"moved to POST /api/v1/oidc/{slug}/authorize"}`, rr.Body.String(), path)
			assert.Empty(t, rr.Header().Get("Location"), path)
		}
	})

	t.Run("google", func(t *testing.T) {
		rr := post("/api/v1/oauth/google/authorize", `{"invite_token":"`+invite+`"}`)
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "not enabled")
		assert.Equal(t, http.StatusGone, get("/api/v1/oauth/google/authorize?invite_token="+invite).Code, "retired, enabled or not")

		f.as.oauthConfig = &OAuthConfig{Enabled: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}
		u, st := started(post("/api/v1/oauth/google/authorize", `{"invite_token":"`+invite+`","return_to":"/welcome"}`))
		assert.Equal(t, "google-client", u.Query().Get("client_id"))
		assert.Equal(t, invite, st.InviteToken)
		assert.Equal(t, "/welcome", st.RedirectURI)
		assert.Equal(t, f.adminAccount, st.AccountID)
		assert.Equal(t, http.StatusBadRequest, post("/api/v1/oauth/google/authorize", `[`).Code)

		// The GET form is retired: 410, with an invitation or without.
		for _, path := range []string{"/api/v1/oauth/google/authorize?invite_token=" + invite, "/api/v1/oauth/google/authorize"} {
			rr = get(path)
			assert.Equal(t, http.StatusGone, rr.Code, path)
			assert.JSONEq(t, `{"error":"moved to POST /api/v1/oauth/google/authorize"}`, rr.Body.String(), path)
		}
	})

	t.Run("callback", func(t *testing.T) {
		idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"invalid_grant","error_description":"made-up-provider-text"}`, http.StatusBadRequest)
		}))
		t.Cleanup(idp.Close)
		fakeIdP(f.as, idp.URL)
		conn := user.NewOIDCConnection(f.tenant, "callback", idp.URL, "client-id", "client-secret", "https://console.example.com/api/v1/oidc/callback/callback")
		require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))
		callback := func(state string) string {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/oidc/callback/callback?code=made-up-code&state="+url.QueryEscape(state), nil)
			rr := httptest.NewRecorder()
			f.as.Srv.Handler.ServeHTTP(rr, r)
			require.Equal(t, http.StatusFound, rr.Code, rr.Body.String())
			return rr.Header().Get("Location")
		}
		body, err := json.Marshal(map[string]string{"return_to": "/\t/elsewhere.example.com/x"})
		require.NoError(t, err)
		u, _ := started(post("/api/v1/oidc/callback/authorize", string(body)))
		loc := callback(u.Query().Get("state"))
		assert.Equal(t, "/#oidc_error=sign_in_failed", loc, "the reason stays out of the fragment")

		// A state stored before this release is held to the same rule.
		require.NoError(t, f.as.Store().PutOAuthState(user.NewOIDCState("made-up-old-state", f.tenant, "nonce", "/\t/elsewhere.example.com/x", "")))
		assert.Equal(t, "/#oidc_error=sign_in_failed", callback("made-up-old-state"))
	})

	f.noLeak(t, []string{invite})
}

// retiredAuthorizeForms are the GET authorize routes, which took the
// invitation token in the query string until platform v0.41.0 and now
// answer 410 whatever it holds.
var retiredAuthorizeForms = []string{
	"/api/v1/oauth/google/authorize",
	"/api/v1/oidc/{slug}/authorize",
}

// TestNoRouteTakesAnInvitationTokenInTheURL: no route but the
// retired ones (which answer 410) has a token in its path, the retired GET
// authorize forms answer 410 with a token in the query, and no handler
// reads an invitation token from a query string.
func TestNoRouteTakesAnInvitationTokenInTheURL(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	retired := map[string]bool{
		"GET /api/v1/invitations/{invitation}":         true,
		"POST /api/v1/invitations/{invitation}/accept": true,
	}
	// The revoke names the invitation by its ID, never its token.
	byID := map[string]bool{"DELETE /api/v1/invitations/{invitation}": true}
	require.NoError(t, as.Router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil {
			return nil
		}
		methods, _ := route.GetMethods()
		for _, seg := range strings.Split(tpl, "/") {
			name := strings.ToLower(strings.Trim(seg, "{}"))
			if !strings.HasPrefix(seg, "{") || !(strings.Contains(name, "token") || strings.Contains(name, "invitation") || strings.Contains(name, "invite")) {
				continue
			}
			for _, m := range methods {
				if byID[m+" "+tpl] {
					continue
				}
				if !assert.True(t, retired[m+" "+tpl], "%s %s takes a token in its path", m, tpl) {
					continue
				}
				rr := httptest.NewRecorder()
				as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(m, strings.ReplaceAll(tpl, seg, "made-up"), nil))
				assert.Equal(t, http.StatusGone, rr.Code, "%s %s", m, tpl)
			}
		}
		return nil
	}))

	for _, tpl := range retiredAuthorizeForms {
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, strings.ReplaceAll(tpl, "{slug}", "made-up")+"?invite_token=made-up-token", nil))
		assert.Equal(t, http.StatusGone, rr.Code, "GET %s", tpl)
	}

	// The handlers that read "invite_token" or "invitation" from a query.
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		if !bytes.Contains(src, []byte("Query()")) {
			continue
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Get" {
					return true
				}
				inner, ok := sel.X.(*ast.CallExpr)
				if !ok {
					return true
				}
				if q, ok := inner.Fun.(*ast.SelectorExpr); !ok || q.Sel.Name != "Query" {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok {
					return true
				}
				key := strings.ToLower(strings.Trim(lit.Value, "\"`"))
				if strings.Contains(key, "invite") || strings.Contains(key, "invitation") {
					found[fn.Name.Name] = true
					t.Errorf("%s (%s) reads %s from the query string", fn.Name.Name, name, key)
				}
				return true
			})
		}
	}
	assert.Empty(t, found, "no handler reads an invitation from the query string")
}
