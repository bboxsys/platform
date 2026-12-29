package admin

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// viewerMay are the routes of the admin a viewer may call although their
// method is not a read: its own sign-in and profile (BearerViewer), a
// session's token (BasicOrBearer), and the routes that take no bearer at
// all (pairing, sign-in, invitations, the identity provider's callbacks).
// A route added to the admin that is not a read is closed to a viewer
// unless it is named here, with its reason.
var viewerMay = map[string]string{
	"POST /api/v1/users/me/credentials":            "own",
	"POST /api/v1/users/me/revoke-sessions":        "own",
	"POST /api/v1/users/{userID}/token":            "sign-in: the signed-in user's own token",
	"POST /api/v1/users/me/photo":                  "own",
	"DELETE /api/v1/users/me/photo":                "own",
	"PUT /api/v1/users/me/password":                "own",
	"PUT /api/v1/users/me/theme":                   "own",
	"PUT /api/v1/users/me/preferences/{key}":       "own",
	"DELETE /api/v1/users/me/preferences/{key}":    "own",
	"POST /api/v1/telegram/codes":                  "own",
	"DELETE /api/v1/telegram/link":                 "own",
	"POST /api/v1/users/me/totp":                   "own",
	"POST /api/v1/users/me/totp/confirm":           "own",
	"POST /api/v1/users/me/totp/remove":            "own",
	"POST /api/v1/apikeys":                         "own: a viewer's key reads only, as its holder does",
	"DELETE /api/v1/apikeys/{id}":                  "own",
	"POST /api/v1/agents/pair":                     "no bearer",
	"POST /api/v1/agents/signin":                   "no bearer",
	"POST /api/v1/agents/renew":                    "an agent's own renewal",
	"POST /api/v1/nodes/pair":                      "no bearer",
	"POST /api/v1/services/pair":                   "no bearer",
	"POST /api/v1/services/signin":                 "no bearer",
	"POST /api/v1/services/renew":                  "a service's own renewal: the body is the proof",
	"POST /api/v1/users/me/step-up":                "own",
	"POST /api/v1/service-tokens":                  "own: the caller's own token, good at one service",
	"POST /api/v1/oidc/{slug}/authorize":           "no bearer",
	"POST /api/v1/oauth/google/authorize":          "no bearer",
	"POST /api/v1/oauth/google/callback":           "no bearer",
	"POST /api/v1/invitations/lookup":              "no bearer",
	"POST /api/v1/invitations/redeem":              "no bearer",
	"POST /api/v1/invitations/{invitation}/accept": "no bearer",
}

var pathVar = regexp.MustCompile(`\{[^}]+\}`)

// TestAViewerWritesNothingOfTheAdmin walks every route of the admin's
// router: a request of a viewer whose method is not a read is answered 403
// before any handler runs, on every route but those of viewerMay.
func TestAViewerWritesNothingOfTheAdmin(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	tenant := makeAccount(t, as, "tenant-viewer")
	as.auth.AddTrustedAccount(tenant)
	viewer := makeTokenTestUser(t, as, tenant, "viewer@tenant-viewer.example.com", []string{user.RoleViewer})
	member := makeTokenTestUser(t, as, tenant, "member@tenant-viewer.example.com", []string{user.RoleUser})

	type route struct{ method, template string }
	var routes []route
	require.NoError(t, as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		template, err := r.GetPathTemplate()
		if err != nil {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			if m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions {
				routes = append(routes, route{m, template})
			}
		}
		return nil
	}))
	require.NotEmpty(t, routes)
	sort.Slice(routes, func(i, j int) bool { return routes[i].template+routes[i].method < routes[j].template+routes[j].method })

	seen := map[string]bool{}
	closed := 0
	for _, rt := range routes {
		name := rt.method + " " + rt.template
		if _, ok := viewerMay[name]; ok {
			seen[name] = true
			continue
		}
		path := pathVar.ReplaceAllString(rt.template, "x")
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, tokenRequest(t, tenant, viewer, rt.method, path, "", nil))
		assert.Equal(t, http.StatusForbidden, rr.Code, name)
		closed++
	}
	assert.Greater(t, closed, 40, "the walk found the admin's writes")
	for name := range viewerMay {
		assert.True(t, seen[name], "viewerMay names a route the admin does not have: %s", name)
	}

	call := func(u tokenTestUser, method, path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, tokenRequest(t, tenant, u, method, path, body, nil))
		return rr
	}
	// A write that only its handler guards answers "read only", and a user
	// of the same account is not refused that way.
	for _, w := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/apitokens"},
		{http.MethodPut, "/api/v1/secrets/x"},
		{http.MethodPost, "/api/v1/pairing-tokens"},
	} {
		rr := call(viewer, w.method, w.path, "{}")
		assert.Equal(t, http.StatusForbidden, rr.Code, w.path)
		assert.Contains(t, rr.Body.String(), "read only", w.path)
		assert.NotContains(t, call(member, w.method, w.path, "{}").Body.String(), "read only", w.path)
	}
	// It reads, and its own profile stays its own.
	assert.Equal(t, http.StatusOK, call(viewer, http.MethodGet, "/api/v1/roles", "").Code)
	assert.Equal(t, http.StatusOK, call(viewer, http.MethodGet, "/api/v1/apitokens", "").Code)
	rr := call(viewer, http.MethodPut, "/api/v1/users/me/preferences/density", `{"value":"compact"}`)
	assert.NotEqual(t, http.StatusForbidden, rr.Code, strings.TrimSpace(rr.Body.String()))
	rr = call(viewer, http.MethodGet, "/api/v1/users/me/preferences", "")
	assert.Equal(t, http.StatusOK, rr.Code)

	// The role on record decides at the request: made a user, the same
	// token writes.
	_, err := as.Store().UpdateUser(tenant, viewer.user.ID, func(u *user.User) error { u.SetRoles([]string{user.RoleUser}); return nil })
	require.NoError(t, err)
	assert.NotContains(t, call(viewer, http.MethodPost, "/api/v1/apitokens", "{}").Body.String(), "read only")
}
