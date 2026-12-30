package admin

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/gorilla/mux"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capabilityRoutes are the admin's routes a capability opens, by capability:
// the whole of what RequireCapability guards, and the one list whose handler
// asks for one beside the administrators it lets in. A route added here is a
// decision about what a machine may do.
var capabilityRoutes = map[string][]string{
	CapabilityIdentitiesResolve: {"POST /api/v1/identities/resolve"},
	CapabilityAgentsManage: {
		"PUT /api/v1/managed-agents/{account}/{name}", "DELETE /api/v1/managed-agents/{account}/{name}",
		"GET /api/v1/managed-agents", "GET /api/v1/managed-agents/removals",
	},
	CapabilityGatewayKeys: {"GET /api/v1/ai/upstream-keys/{name}", "PUT /api/v1/ai/upstream-keys/{name}"},
	// The gateway's own routes.
	CapabilityGatewayRead: {},
}

// capabilityFixture is an admin server with a service that holds each
// capability, one that holds them all, and one in a process that holds none.
type capabilityFixture struct {
	*vaultFixture
	services map[string]*user.Service
	bearers  map[string]string
}

func (f *vaultFixture) service(t *testing.T, account, name string, roles ...string) (*user.Service, string) {
	t.Helper()
	svc, err := f.as.Store().NewService(&user.UserConfig{AccountID: account, Name: name, Roles: roles})
	require.NoError(t, err)
	return svc, f.serviceBearer(t, account, svc)
}

func (f *vaultFixture) serviceBearer(t *testing.T, account string, svc *user.Service) string {
	t.Helper()
	kp, err := f.as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	tok, err := svc.IssueToken(kp, nil, time.Now().Add(time.Hour))
	require.NoError(t, err)
	return tok
}

func platformCapabilities() []string {
	return []string{CapabilityIdentitiesResolve, CapabilityAgentsManage, CapabilityGatewayKeys, CapabilityGatewayRead}
}

func newCapabilityFixture(t *testing.T) *capabilityFixture {
	t.Helper()
	// A walk of the routes sets the log level, which is the process's.
	level := zerolog.GlobalLevel()
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	f := &capabilityFixture{vaultFixture: newVaultFixture(t), services: map[string]*user.Service{}, bearers: map[string]string{}}
	var set []processIdentity
	add := func(process, name string, capabilities ...string) {
		svc, bearer := f.service(t, f.adminAccount, name)
		f.services[name], f.bearers[name] = svc, bearer
		set = append(set, processIdentity{Process: process, Kind: AgentKindHost, AccountID: f.adminAccount, Service: name, PublicKey: svc.PublicKey, Capabilities: capabilities})
	}
	for _, c := range platformCapabilities() {
		add("each", c, c)
	}
	add("all", "holds_all", platformCapabilities()...)
	add("plain", "holds_none")
	require.NoError(t, f.as.st.setProcessIdentities(set))
	return f
}

// TestRequireCapability is the table of who a route that names a capability
// lets in: the service identity the host gave it to, and nobody else. All
// the others get one answer, whatever they are.
func TestRequireCapability(t *testing.T) {
	f := newCapabilityFixture(t)
	const capability = CapabilityAgentsManage
	reached := ""
	f.as.Router.HandleFunc("/api/v1/test/holder", f.as.auth.RequireCapability(capability, func(w http.ResponseWriter, r *http.Request) {
		reached = UserIDFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	holder := f.services[capability]
	key := func(kind, account, publicKey, identity string) string {
		_, secret, err := f.as.Store().addAPIKey(apiKeyRecord{Account: account, PublicKey: publicKey, Kind: kind, Identity: identity, Name: "table"}, 0)
		require.NoError(t, err)
		return secret
	}
	member := makeTokenTestUser(t, f.as, f.adminAccount, "member@admin.example.com", []string{user.RoleUser})
	viewer := makeTokenTestUser(t, f.as, f.adminAccount, "viewer@admin.example.com", []string{user.RoleViewer})
	// The host names an agent and a user too: setProcessIdentities refuses
	// both, and the roles of an identity are no capability.
	agent, agentBearer := f.agentToken(t, f.adminAccount, "reader")
	roles, rolesBearer := f.service(t, f.adminAccount, "roles_alone", user.RoleAdministrator, capability)
	// The holder's name in another account, and a service on no list.
	_, namesake := f.service(t, f.tenant, capability, user.RoleAdministrator)
	_, unlisted := f.service(t, f.adminAccount, "unlisted")
	for name, publicKey := range map[string]string{"reader": agent.PublicKey, member.user.ID: member.user.PublicKey, "roles_alone_too": roles.PublicKey, "nobody": "UNOBODY"} {
		assert.Error(t, f.as.st.setProcessIdentities([]processIdentity{{Process: "p", AccountID: f.adminAccount, Service: name, PublicKey: publicKey, Capabilities: []string{capability}}}), name)
	}
	// A token of the holder with everything a token can carry.
	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	stuffed := *f.services["holds_none"]
	stuffed.Roles = []string{user.RoleAdministrator, capability, "capability:" + capability, "capabilities=" + capability}
	stuffedBearer, err := stuffed.IssueToken(kp, &user.NATSPermissions{PublishAllow: []string{capability}}, time.Now().Add(time.Hour))
	require.NoError(t, err)

	const forbiddenAnswer = `{"result":"error", "message": "forbidden"}`
	for _, c := range []struct {
		name, account, bearer string
		status                int
	}{
		{"the service that holds it", f.adminAccount, f.bearers[capability], http.StatusNoContent},
		{"the service that holds them all", f.adminAccount, f.bearers["holds_all"], http.StatusNoContent},
		{"a super administrator", f.adminAccount, f.super.bearer, http.StatusForbidden},
		{"an account administrator", f.tenant, f.tenantAdmin.bearer, http.StatusForbidden},
		{"a user", f.adminAccount, member.bearer, http.StatusForbidden},
		{"a viewer", f.adminAccount, viewer.bearer, http.StatusForbidden},
		{"an API key of a super administrator", f.adminAccount, key(IdentityKindUser, f.adminAccount, f.super.user.PublicKey, f.super.user.ID), http.StatusForbidden},
		{"an API key of the holder", f.adminAccount, key(IdentityKindService, f.adminAccount, holder.PublicKey, holder.ID), http.StatusForbidden},
		{"an agent", f.adminAccount, agentBearer, http.StatusForbidden},
		{"a service with the administrator role and the capability's name as a role", f.adminAccount, rolesBearer, http.StatusForbidden},
		{"a token that carries the capability's name wherever it can", f.adminAccount, stuffedBearer, http.StatusForbidden},
		{"a service of a process that holds none", f.adminAccount, f.bearers["holds_none"], http.StatusForbidden},
		{"a service on no list", f.adminAccount, unlisted, http.StatusForbidden},
		{"a service whose capability names another route", f.adminAccount, f.bearers[CapabilityGatewayKeys], http.StatusForbidden},
		{"another account's service of the holder's name", f.tenant, namesake, http.StatusForbidden},
		{"another account's service, naming the holder's account", f.adminAccount, namesake, http.StatusUnauthorized},
		{"the holder, naming another account", f.tenant, f.bearers[capability], http.StatusUnauthorized},
		{"nobody", f.adminAccount, "", http.StatusUnauthorized},
	} {
		// What a request carries besides changes nothing.
		for _, path := range []string{"/api/v1/test/holder", "/api/v1/test/holder?capability=" + capability + "&capabilities=" + capability + "&userID=" + holder.PublicKey} {
			for _, method := range []string{http.MethodGet, http.MethodPut} {
				reached = ""
				r := httptest.NewRequest(method, path, strings.NewReader(`{"capabilities":["`+capability+`"],"public_key":"`+holder.PublicKey+`"}`))
				r.Header.Set("X-Blackbox-AccountID", c.account)
				r.Header.Set("X-Blackbox-UserID", holder.PublicKey)
				r.Header.Set("X-Blackbox-Capability", capability)
				r.Header.Set("X-Blackbox-Capabilities", capability)
				if c.bearer != "" {
					r.Header.Set("Authorization", "Bearer "+c.bearer)
				}
				rr := httptest.NewRecorder()
				f.as.Router.ServeHTTP(rr, r)
				assert.Equal(t, c.status, rr.Code, "%s: %s %s: %s", c.name, method, path, rr.Body.String())
				assert.Equal(t, c.status == http.StatusNoContent, reached != "", c.name)
				if c.status == http.StatusForbidden {
					assert.Equal(t, forbiddenAnswer, strings.TrimSpace(rr.Body.String()), c.name)
				}
			}
		}
	}
	assert.NotContains(t, f.logs.all(), holder.Seed)
}

// TestOnlyAServiceHoldsACapability: what is held ends with the identity it
// was given to, and one made again under its name holds nothing.
func TestOnlyAServiceHoldsACapability(t *testing.T) {
	f := newCapabilityFixture(t)
	st := f.as.Store()
	const capability = CapabilityGatewayKeys
	svc := f.services[capability]
	holds := func(account, publicKey, capability string) bool {
		t.Helper()
		ok, err := st.HasCapability(account, publicKey, capability)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, holds(f.adminAccount, svc.PublicKey, capability))
	assert.False(t, holds(f.tenant, svc.PublicKey, capability), "another account")
	assert.False(t, holds(f.adminAccount, svc.PublicKey, CapabilityAgentsManage), "another capability")
	assert.False(t, holds(f.adminAccount, svc.PublicKey, ""), "none named")
	assert.False(t, holds(f.adminAccount, "", capability), "no key")
	assert.False(t, holds("", "", capability), "nothing")
	for _, u := range []*user.User{f.super.user, f.tenantAdmin.user, f.member.user} {
		assert.False(t, holds(u.AccountID, u.PublicKey, capability))
	}

	// Made again under the name: the id is the same, the key is not.
	again, bearer := f.service(t, f.adminAccount, capability)
	assert.Equal(t, svc.ID, again.ID)
	assert.False(t, holds(f.adminAccount, svc.PublicKey, capability), "the identity that is gone")
	assert.False(t, holds(f.adminAccount, again.PublicKey, capability), "its successor")
	const path = "/api/v1/ai/upstream-keys/x"
	assert.Equal(t, http.StatusForbidden, f.do(t, bearer, f.adminAccount, http.MethodGet, path, nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.bearers[capability], f.adminAccount, http.MethodGet, path, nil).status)

	// Deleted by the route: its bearer is refused at once.
	gone := f.services["holds_all"]
	assert.NotEqual(t, http.StatusForbidden, f.do(t, f.bearers["holds_all"], f.adminAccount, http.MethodGet, path, nil).status)
	require.Equal(t, http.StatusNoContent, f.do(t, f.super.bearer, f.adminAccount, http.MethodDelete, "/api/v1/services/"+gone.ID, nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.bearers["holds_all"], f.adminAccount, http.MethodGet, path, nil).status)
	assert.False(t, holds(f.adminAccount, gone.PublicKey, capability))

	// The next set replaces the one before, whole.
	require.NoError(t, st.setProcessIdentities(nil))
	assert.False(t, holds(f.adminAccount, f.services[CapabilityGatewayRead].PublicKey, CapabilityGatewayRead))
}

// TestSetProcessIdentities: a set with one entry that is wrong changes
// nothing, its error names the process, and what is handed out is a copy.
func TestSetProcessIdentities(t *testing.T) {
	f := newCapabilityFixture(t)
	st := f.as.Store()
	svc := f.services["holds_none"]
	good := processIdentity{Process: "work", AccountID: f.adminAccount, Service: "holds_none", PublicKey: svc.PublicKey,
		Capabilities: []string{"jobs.run", CapabilityGatewayRead, "jobs.run"}, Permissions: &user.NATSPermissions{PublishAllow: []string{"a"}}}
	change := func(fn func(*processIdentity)) []processIdentity {
		bad := good.clone()
		bad.Process = "bad-one"
		fn(&bad)
		return []processIdentity{good, bad}
	}
	for name, list := range map[string][]processIdentity{
		"twice":           {good, func() processIdentity { p := good; p.Process = "bad-one"; return p }()},
		"no account":      change(func(p *processIdentity) { p.AccountID = "" }),
		"no name":         change(func(p *processIdentity) { p.Service = "" }),
		"no key":          change(func(p *processIdentity) { p.PublicKey = "" }),
		"another name":    change(func(p *processIdentity) { p.Service = "holds_all" }),
		"another account": change(func(p *processIdentity) { p.AccountID = f.tenant }),
		"a wildcard":      change(func(p *processIdentity) { p.Capabilities = []string{"*"} }),
		"a pattern":       change(func(p *processIdentity) { p.Capabilities = []string{"agents.*"} }),
		"one word":        change(func(p *processIdentity) { p.Capabilities = []string{"agents"} }),
		"an empty one":    change(func(p *processIdentity) { p.Capabilities = []string{""} }),
	} {
		err := st.setProcessIdentities(list)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "bad-one", name)
		held, err := st.HasCapability(f.adminAccount, f.services["holds_all"].PublicKey, CapabilityAgentsManage)
		require.NoError(t, err)
		assert.True(t, held, "the set before stands: "+name)
	}

	require.NoError(t, st.setProcessIdentities([]processIdentity{good}))
	good.Capabilities[0], good.Permissions.PublishAllow[0] = "agents.manage", "b"
	for range 2 {
		p, ok := st.processIdentity(f.adminAccount, svc.PublicKey)
		require.True(t, ok)
		assert.Equal(t, []string{CapabilityGatewayRead, "jobs.run"}, p.Capabilities)
		assert.Equal(t, []string{"a"}, p.Permissions.PublishAllow)
		p.Capabilities[0], p.Permissions.PublishAllow[0] = "agents.manage", "b"
		require.Len(t, st.processIdentities(), 1)
		st.processIdentities()[0].Capabilities[0] = "agents.manage"
	}
	_, ok := st.processIdentity(f.adminAccount, f.services["holds_all"].PublicKey)
	assert.False(t, ok)
}

// walkAdminRoutes lists the admin's /api/v1 operations, each with a path.
func walkAdminRoutes(t *testing.T, as *AdminServer) [][2]string {
	t.Helper()
	var out [][2]string
	require.NoError(t, as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		template, err := r.GetPathTemplate()
		if err != nil || !strings.HasPrefix(template, "/api/v1/") {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			out = append(out, [2]string{m, template})
		}
		return nil
	}))
	sort.Slice(out, func(i, j int) bool { return out[i][1]+out[i][0] < out[j][1]+out[j][0] })
	return out
}

// TestACapabilityOpensItsRoutesAlone walks every route of the admin as a
// service that holds one capability, or all of them, and as one that holds
// none. The answers differ on the routes capabilityRoutes names for it and
// nowhere else, so a capability is no way past an administrator's gate.
func TestACapabilityOpensItsRoutesAlone(t *testing.T) {
	f := newCapabilityFixture(t)
	require.NoError(t, f.as.EnableTelegram(TelegramOptions{MayLink: func(*user.User) bool { return true }}))
	require.NoError(t, f.as.EnableNodes())
	routes := walkAdminRoutes(t, f.as)
	require.Greater(t, len(routes), 120)
	guarded := map[string]string{}
	for c, list := range capabilityRoutes {
		for _, r := range list {
			guarded[r] = c
		}
	}
	status := func(name, method, template string) int {
		return f.do(t, f.bearers[name], f.adminAccount, method, pathVar.ReplaceAllString(template, "walkvalue"), map[string]any{}).status
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		operation := rt[0] + " " + rt[1]
		none := status("holds_none", rt[0], rt[1])
		if c, ok := guarded[operation]; ok {
			seen[operation] = true
			assert.Equal(t, http.StatusForbidden, none, operation+" without the capability")
			if operation == "GET /api/v1/managed-agents" {
				continue // its handler's, and tested with it
			}
			for _, name := range append(platformCapabilities(), "holds_all") {
				got := status(name, rt[0], rt[1])
				assert.Equal(t, name == c || name == "holds_all", got != http.StatusForbidden && got != http.StatusUnauthorized, "%s as %s: %d", operation, name, got)
			}
			assert.Equal(t, http.StatusForbidden, f.do(t, f.super.bearer, f.adminAccount, rt[0], pathVar.ReplaceAllString(rt[1], "walkvalue"), map[string]any{}).status,
				operation+" as a super administrator")
			continue
		}
		for _, name := range append(platformCapabilities(), "holds_all") {
			assert.Equal(t, none, status(name, rt[0], rt[1]), "%s as %s", operation, name)
		}
	}
	for r := range guarded {
		assert.True(t, seen[r], "capabilityRoutes names a route the admin does not have: %s", r)
	}
}

// sourceCalls lists, for each non-test file of the package, the functions
// and methods it calls by name, with the function each call is in.
func sourceCalls(t *testing.T, name string) (callers []string) {
	t.Helper()
	files, err := os.ReadDir(".")
	require.NoError(t, err)
	parsed := 0
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file.Name(), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		parsed++
		for _, decl := range tree.Decls {
			in := file.Name()
			if fn, ok := decl.(*ast.FuncDecl); ok {
				in += " " + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				// A method value counts too: it can be called elsewhere.
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
					callers = append(callers, in)
				}
				return true
			})
		}
	}
	require.Greater(t, parsed, 50)
	sort.Strings(callers)
	return slices.Compact(callers)
}

// TestNoRouteGivesACapability: every route is called by a super
// administrator and by the service itself with a body that asks for
// capabilities wherever one could be read, and the set stays as the host
// gave it. The way in has no caller but the host's method, which has none in
// the package, and neither the store nor a token holds a capability.
func TestNoRouteGivesACapability(t *testing.T) {
	assert.Empty(t, slices.DeleteFunc(sourceCalls(t, "setProcessIdentities"), func(c string) bool {
		return c == "service_processes.go SetServiceProcesses"
	}), "only SetServiceProcesses sets the capabilities")
	assert.Empty(t, sourceCalls(t, "SetServiceProcesses"), "it is the host's to call")

	f := newCapabilityFixture(t)
	want := map[string][]string{}
	for _, p := range f.as.st.processIdentities() {
		want[p.PublicKey] = p.Capabilities
	}
	plain := f.services["holds_none"]
	asked := append(platformCapabilities(), "jobs.run")
	body := map[string]any{
		"capabilities": asked, "Capabilities": asked, "capability": asked[0], "process": "each", "kind": AgentKindHost,
		"name": "holds_none", "public_key": plain.PublicKey, "public_keys": []string{plain.PublicKey}, "account_id": f.adminAccount,
		"roles": []string{user.RoleUser}, "services": []any{map[string]any{"service": "holds_none", "capabilities": asked}},
	}
	// Those that would end the session or the identity the walk goes on with.
	skip := map[string]bool{"POST /api/v1/users/me/revoke-sessions": true}
	for _, rt := range walkAdminRoutes(t, f.as) {
		if skip[rt[0]+" "+rt[1]] {
			continue
		}
		path := pathVar.ReplaceAllString(rt[1], "walkvalue")
		f.do(t, f.super.bearer, f.adminAccount, rt[0], path, body)
		f.do(t, f.bearers["holds_none"], f.adminAccount, rt[0], path, body)
	}
	got := map[string][]string{}
	for _, p := range f.as.st.processIdentities() {
		got[p.PublicKey] = p.Capabilities
	}
	assert.Equal(t, want, got)
	for _, c := range asked {
		held, err := f.as.Store().HasCapability(f.adminAccount, plain.PublicKey, c)
		require.NoError(t, err)
		assert.False(t, held, c)
	}

	// Nothing of the set is in the store: a fresh one, without the walk.
	clean := newCapabilityFixture(t)
	records := 0
	require.NoError(t, clean.as.Store().View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			records++
			for _, c := range platformCapabilities() {
				// The fixture names its services after what they hold.
				rest := strings.ReplaceAll(string(value), `:`+c+`"`, "")
				rest = strings.ReplaceAll(rest, `"name":"`+c+`"`, "")
				assert.NotContains(t, rest, c, key)
			}
			assert.NotContains(t, strings.ToLower(string(value)), "capabilit", key)
			return nil
		})
	}))
	assert.Greater(t, records, 10)
	// Nor in the token the admin mints for one.
	token, _, err := clean.as.mintServiceToken(clean.adminAccount, clean.services["holds_all"])
	require.NoError(t, err)
	claims, err := user.DecodeUserClaims(token)
	require.NoError(t, err)
	raw, err := json.Marshal(claims)
	require.NoError(t, err)
	for _, c := range platformCapabilities() {
		assert.NotContains(t, string(raw), c)
	}
	assert.NotContains(t, strings.ToLower(string(raw)), "capabilit")
}

var jwtInAnswer = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

// TestNoRouteAnswersATokenForAnother: UserToken is the host's method and no
// route's. Nothing in the package calls it, and no answer to a super
// administrator or to a service that holds every capability carries a token
// of a user who is not the caller, wherever the request names that user.
func TestNoRouteAnswersATokenForAnother(t *testing.T) {
	assert.Empty(t, sourceCalls(t, "UserToken"), "UserToken is for the host alone")

	f := newCapabilityFixture(t)
	victim := makeTokenTestUser(t, f.as, f.adminAccount, "victim@admin.example.com", []string{user.RoleUser}).user
	body := map[string]any{
		"user_id": victim.ID, "userID": victim.ID, "id": victim.ID, "email": victim.Email, "account_id": f.adminAccount,
		"public_key": victim.PublicKey, "public_keys": []string{victim.PublicKey}, "identity": victim.ID,
	}
	tokens := 0
	for _, rt := range walkAdminRoutes(t, f.as) {
		operation := rt[0] + " " + rt[1]
		if operation == "POST /api/v1/users/me/revoke-sessions" || rt[0] == http.MethodDelete {
			continue // it ends the caller's sessions, or the victim
		}
		path := strings.ReplaceAll(rt[1], "{accountID}", f.adminAccount)
		path = pathVar.ReplaceAllString(path, victim.ID)
		for name, c := range map[string]struct{ bearer, key string }{
			"a super administrator": {f.super.bearer, f.super.user.PublicKey},
			"a service":             {f.bearers["holds_all"], f.services["holds_all"].PublicKey},
		} {
			answer := f.do(t, c.bearer, f.adminAccount, rt[0], path+"?accountID="+f.adminAccount+"&userID="+victim.ID+"&account_id="+f.adminAccount, body)
			for _, tok := range jwtInAnswer.FindAllString(string(answer.body), -1) {
				claims, err := user.DecodeUserClaims(tok)
				if err != nil {
					continue // an account's or an operator's
				}
				tokens++
				assert.NotEqual(t, victim.PublicKey, claims.Subject, "%s as %s answers a token of another user", operation, name)
			}
		}
	}
	assert.Positive(t, tokens, "the walk found the routes that answer the caller's own token")
}

// TestServicesListShowsTheProcess: a row has the process and what the
// service may do, and neither for a service in none.
func TestServicesListShowsTheProcess(t *testing.T) {
	f := newCapabilityFixture(t)
	f.service(t, f.adminAccount, "unlisted")
	var rows []map[string]json.RawMessage
	rr := f.do(t, f.super.bearer, f.adminAccount, http.MethodGet, "/api/v1/services", nil)
	require.Equal(t, http.StatusOK, rr.status)
	rr.decode(t, &rows)
	byName := map[string]map[string]json.RawMessage{}
	for _, row := range rows {
		var name string
		require.NoError(t, json.Unmarshal(row["name"], &name))
		byName[name] = row
	}
	assert.JSONEq(t, `"all"`, string(byName["holds_all"]["process"]))
	assert.JSONEq(t, `["agents.manage","gateway.keys","gateway.read","identities.resolve"]`, string(byName["holds_all"]["capabilities"]))
	assert.JSONEq(t, `"plain"`, string(byName["holds_none"]["process"]))
	assert.NotContains(t, byName["holds_none"], "capabilities")
	require.Contains(t, byName, "unlisted")
	assert.NotContains(t, byName["unlisted"], "process")
	assert.NotContains(t, byName["unlisted"], "capabilities")
	assert.NotContains(t, string(rr.body), f.services["holds_all"].Seed)
}

// TestAProcessIdentitysFileIsASuperAdministrators: who holds a service's
// credentials file is that service, so an account's own administrator does
// not get the file of one the host gave rights past the account.
func TestAProcessIdentitysFileIsASuperAdministrators(t *testing.T) {
	f := newVaultFixture(t)
	svc, _ := f.service(t, f.tenant, "worker")
	path := "/api/v1/services/" + svc.ID + "/credentials"
	assert.Equal(t, http.StatusOK, f.do(t, f.tenantAdmin.bearer, f.tenant, http.MethodPost, path, nil).status, "in no process, as before")

	require.NoError(t, f.as.st.setProcessIdentities([]processIdentity{{Process: "work", AccountID: f.tenant, Service: "worker", PublicKey: svc.PublicKey, Capabilities: []string{CapabilityAgentsManage}}}))
	rr := f.do(t, f.tenantAdmin.bearer, f.tenant, http.MethodPost, path, nil)
	assert.Equal(t, http.StatusForbidden, rr.status)
	assert.NotContains(t, string(rr.body), svc.Seed)
	assert.Equal(t, http.StatusOK, f.do(t, f.super.bearer, f.adminAccount, http.MethodPost, path+"?account_id="+f.tenant, nil).status)
}

// TestEveryCapabilityIsNamed: the root package names what a product that
// hosts the admin uses, and the console says what each opens.
func TestEveryCapabilityIsNamed(t *testing.T) {
	hints, err := os.ReadFile("ui/src/lib/capabilities.ts")
	require.NoError(t, err)
	for _, c := range platformCapabilities() {
		assert.True(t, ValidCapability(c), c)
		assert.Contains(t, string(hints), "'"+c+"':", "admin/ui/src/lib/capabilities.ts does not say what it opens")
		assert.Contains(t, capabilityRoutes, c)
	}
	var _ CapabilityLookup = (*Store)(nil)
	assert.ErrorIs(t, ErrIdentitiesUnavailable, client.ErrIdentitiesUnavailable)
}

// TestACapabilityOpensNothingOutsideTheAPIsRoutes walks what the walk above
// does not see: the assistant with its streams, the relay to the services'
// assistants, which is registered without a method, /mcp, the account JWTs
// and the console's own paths. A service that holds every capability is
// answered there as one that holds none.
func TestACapabilityOpensNothingOutsideTheAPIsRoutes(t *testing.T) {
	f := newCapabilityFixture(t)
	require.NoError(t, f.as.StartAI(AIOptions{Dir: t.TempDir()}))
	f.as.MountAssistantGateway(AssistantGatewayOptions{})
	seen := map[string]bool{}
	for _, rt := range walkAdminRoutes(t, newCapabilityFixture(t).as) {
		seen[rt[0]+" "+rt[1]] = true
	}
	var walked []string
	require.NoError(t, f.as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		template, err := r.GetPathTemplate()
		if err != nil {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			methods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
		}
		for _, method := range methods {
			if seen[method+" "+template] {
				continue
			}
			walked = append(walked, method+" "+template)
			answer := func(name string) (int, string) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				rq := httptest.NewRequest(method, pathVar.ReplaceAllString(template, "walkvalue"), strings.NewReader("{}")).WithContext(ctx)
				rq.Header.Set("X-Blackbox-AccountID", f.adminAccount)
				rq.Header.Set("Authorization", "Bearer "+f.bearers[name])
				rr := httptest.NewRecorder()
				f.as.Srv.Handler.ServeHTTP(rr, rq)
				return rr.Code, answerShape(rr.Body.Bytes())
			}
			status, shape := answer("holds_none")
			gotStatus, gotShape := answer("holds_all")
			assert.Equal(t, status, gotStatus, method+" "+template)
			assert.Equal(t, shape, gotShape, method+" "+template)
		}
		return nil
	}))
	for _, want := range []string{"POST " + MCPPath, "GET " + AssistantServicesPath + "/{service}/{path:.*}", "GET /jwt/v1/accounts/{accountID}"} {
		assert.Contains(t, walked, want)
	}
	assert.Greater(t, len(walked), 30)
}
