package admin

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
)

// machineBearerRoutes are the bearer routes an agent or a service still
// reaches (contract 1.2): its own agent routes, a granted secret's value,
// its own API tokens and the role list. Their handlers decide.
var machineBearerRoutes = map[string]bool{
	"GET /api/v1/agents/me/secrets":    true,
	"GET /api/v1/agents/me/config":     true,
	"POST /api/v1/agents/renew":        true,
	"GET /api/v1/secrets/{name}/value": true,
	"GET /api/v1/apitokens":            true,
	"POST /api/v1/apitokens":           true,
	"GET /api/v1/apitokens/{name}":     true,
	"PUT /api/v1/apitokens/{name}":     true,
	"DELETE /api/v1/apitokens/{name}":  true,
	"GET /api/v1/roles":                true,
}

var routeVar = regexp.MustCompile(`\{([^}:]+)(:[^}]+)?\}`)

// TestWrappedRoutesRefuseAgentsAndServices walks the admin's router and sends
// every route behind RequireSuperAdmin or RequireAdmin an agent's and a
// service's bearer, of the admin account and of a tenant, with the
// administrator role: each must answer 403. A route is taken as wrapped when
// it answers 401 without a bearer and 403 to a tenant's member (role user),
// which both wrappers refuse; the bearer-only list is left to its handlers.
func TestWrappedRoutesRefuseAgentsAndServices(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-walk")
	as.AddHandlers()
	as.EnableNodes()
	st := as.Store()
	admin := as.AdminAccountID()

	bearer := func(account string, base user.UserBase) string {
		t.Helper()
		kp, err := st.GetAccountKeyPair(account)
		require.NoError(t, err)
		a := &user.Agent{UserBase: base}
		tok, err := a.IssueToken(kp, nil, time.Now().Add(time.Hour))
		require.NoError(t, err)
		return tok
	}
	type caller struct {
		name, account, bearer string
	}
	member := makeTokenTestUser(t, as, tenant, "member@tenant-walk.example.com", []string{user.RoleUser})
	var callers []caller
	for _, account := range []string{admin, tenant} {
		agent, err := st.NewAgent(&user.UserConfig{AccountID: account, HostID: "walk-" + account[:6], Hostname: "walk.example.com", Roles: []string{user.RoleAdministrator}})
		require.NoError(t, err)
		svc, err := st.NewService(&user.UserConfig{AccountID: account, Name: "walk_service", Roles: []string{user.RoleAdministrator}})
		require.NoError(t, err)
		callers = append(callers,
			caller{"agent of " + account[:6], account, bearer(account, agent.UserBase)},
			caller{"service of " + account[:6], account, bearer(account, svc.UserBase)},
		)
	}

	send := func(method, path, account, token string) int {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		if account != "" {
			r.Header.Set("X-Blackbox-AccountID", account)
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, r)
		return rr.Code
	}

	type route struct{ method, template, path string }
	var routes []route
	require.NoError(t, as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := r.GetPathTemplate()
		if err != nil || !strings.HasPrefix(tpl, "/api/v1/") {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			return nil
		}
		path := routeVar.ReplaceAllString(tpl, "walkvalue")
		for _, m := range methods {
			routes = append(routes, route{m, tpl, path})
		}
		return nil
	}))
	sort.Slice(routes, func(i, j int) bool { return routes[i].method+routes[i].template < routes[j].method+routes[j].template })

	gated := 0
	for _, rt := range routes {
		key := rt.method + " " + rt.template
		if machineBearerRoutes[key] {
			continue
		}
		if key == "POST /api/v1/users/me/revoke-sessions" {
			continue // the member would end its own sessions
		}
		if send(rt.method, rt.path, admin, "") != http.StatusUnauthorized {
			continue // a public route: it reads no bearer
		}
		if send(rt.method, rt.path, tenant, member.bearer) != http.StatusForbidden {
			continue // the handler decides who may call it
		}
		gated++
		for _, c := range callers {
			if got := send(rt.method, rt.path, c.account, c.bearer); got != http.StatusForbidden {
				t.Errorf("%s as the %s: %d, want 403", key, c.name, got)
			}
		}
	}
	t.Logf("%d wrapped routes", gated)
	require.Greater(t, gated, 60, "the walk reached the gated routes")
}
