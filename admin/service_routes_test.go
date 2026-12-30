package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serviceRoute is one route of docs/INSTALLATION.md: a request that gets past
// the gate and then ends in answers, by the caller it lets in, and the
// status of everybody else.
type serviceRoute struct {
	method, path string
	body         any
	// in is what each caller the route lets in is answered.
	in map[string]int
	// unnamed is in for a host that never names a process; nil is the same.
	unnamed map[string]int
}

const upstreamKeyName = "table-key"

// serviceRoutes is the table: every route a process beside the admin server
// brought, and the one it shares with administrators.
func serviceRoutes(tenant string) []serviceRoute {
	super := func(status int) map[string]int { return map[string]int{"super administrator": status} }
	holder := func(status int) map[string]int { return map[string]int{"holder": status} }
	people := func(status int) map[string]int {
		return map[string]int{"super administrator": status, "administrator": status, "member": status, "viewer": status}
	}
	machines := map[string]int{"agent": 400, "managed agent": 400, "service": 400, "process service": 400, "holder": 400}
	nobody := map[string]int{}
	everyToken := func(status int) map[string]int {
		out := people(status)
		for who := range machines {
			out[who] = status
		}
		return out
	}
	// Off, the step-up is not there for any sign-in's token.
	off := people(404)
	for who := range machines {
		off[who] = 404
	}
	return []serviceRoute{
		{"GET", "/api/v1/services/processes", nil, super(200), nil},
		{"GET", "/api/v1/services/pairing-tokens", nil, super(200), nil},
		{"POST", "/api/v1/services/pairing-tokens", map[string]any{"process": "nameless"}, super(404), nil},
		{"DELETE", "/api/v1/services/pairing-tokens/0123456789abcdef", nil, super(200), nil},
		{"POST", "/api/v1/services/me/status", map[string]any{"version": "v1", "product": nil}, map[string]int{"process service": 200, "holder": 200}, nobody},
		{"POST", "/api/v1/identities/resolve", map[string]any{"account_id": tenant}, holder(200), nobody},
		{"PUT", "/api/v1/managed-agents/" + tenant + "/table", map[string]any{"managed_by": "table", "kind": "host"}, holder(200), nobody},
		{"DELETE", "/api/v1/managed-agents/" + tenant + "/table", nil, holder(200), nobody},
		{"GET", "/api/v1/managed-agents/removals", nil, holder(200), nobody},
		{"GET", "/api/v1/managed-agents", nil, map[string]int{"super administrator": 200, "administrator": 200, "holder": 200}, map[string]int{"super administrator": 200, "administrator": 200}},
		{"PUT", "/api/v1/ai/upstream-keys/" + upstreamKeyName, map[string]any{"key": vaultSecretValue}, holder(204), nobody},
		{"GET", "/api/v1/ai/upstream-keys/" + upstreamKeyName, nil, holder(200), nobody},
		{"POST", "/api/v1/ai/usage/records", map[string]any{"subject": "sys.ai.usage.i.UNOBODY", "data": map[string]any{}}, machines, nil},
		{"GET", "/api/v1/users/me/step-up", nil, people(200), off},
		{"POST", "/api/v1/users/me/step-up", map[string]any{}, people(400), off},
		{"POST", "/api/v1/service-tokens", map[string]any{"audience": "library"}, everyToken(200), everyToken(404)},
	}
}

// openServiceRoutes carry their proof in the body: who sends a bearer beside
// it changes nothing, and what proves nothing is one 401. While no set was
// named they refuse nobody.
var openServiceRoutes = []serviceRoute{
	{method: "POST", path: "/api/v1/services/pair", body: map[string]any{"token": "bbs1.e30", "hostname": "h"}},
	{method: "POST", path: "/api/v1/services/signin", body: map[string]any{"kind": "kubernetes", "credential": "x"}},
	{method: "POST", path: "/api/v1/services/renew", body: map[string]any{"public_key": "UNOBODY", "at": "2026-01-02T03:04:05Z", "signature": "x"}},
}

// TestTheTableOfEveryServiceRouteAndCaller calls every route of a service
// process as every kind of caller, at a host that named its processes and at
// one that never did. A route added to the admin under one of these paths
// and not here fails.
func TestTheTableOfEveryServiceRouteAndCaller(t *testing.T) {
	for _, named := range []bool{true, false} {
		f := newVaultFixture(t)
		require.NoError(t, f.as.InitAIUsageStore(t.TempDir()+"/usage.db", 0))
		if named {
			require.NoError(t, f.as.EnableStepUp(StepUpOptions{Required: true, Window: time.Minute}))
			require.NoError(t, f.as.SetTokenAudiences([]string{"library"}))
		}
		bearers, seeds := f.everyCaller(t, named)

		routes := serviceRoutes(f.tenant)
		covered := map[string]bool{}
		for _, rt := range append(slices.Clone(openServiceRoutes), routes...) {
			covered[rt.method+" "+rt.path] = true
		}
		mine := regexp.MustCompile(`^/api/v1/(services/(processes|pair|signin|renew|me/|pairing-tokens)|identities/resolve|managed-agents|ai/upstream-keys|ai/usage/records|users/me/step-up|service-tokens)`)
		for _, rt := range walkAdminRoutes(t, f.as) {
			if !mine.MatchString(rt[1]) {
				continue
			}
			path := strings.NewReplacer("{account}", f.tenant, "{name}", "table", "{id}", "0123456789abcdef").Replace(rt[1])
			path = strings.Replace(path, "upstream-keys/table", "upstream-keys/"+upstreamKeyName, 1)
			assert.True(t, covered[rt[0]+" "+path], "%s %s is not in the table", rt[0], rt[1])
		}

		ask := func(rt serviceRoute, who string, want int) {
			t.Helper()
			c := bearers[who]
			rr := f.send(t, c.bearer, c.account, rt.method, rt.path, rt.body)
			what := rt.method + " " + rt.path + " as " + who
			if !named {
				what += ", no process named"
			}
			assert.Equal(t, want, rr.Code, "%s: %s", what, rr.Body)
			if want == http.StatusServiceUnavailable {
				assert.Equal(t, "5", rr.Header().Get("Retry-After"), what)
			}
			for _, seed := range seeds {
				assert.NotContains(t, rr.Body.String(), seed, what)
			}
			if !strings.Contains(rt.path, "/upstream-keys/") || rr.Code != http.StatusOK {
				assert.NotContains(t, rr.Body.String(), vaultSecretValue, what)
			}
		}
		for _, rt := range routes {
			in := rt.in
			if !named && rt.unnamed != nil {
				in = rt.unnamed
			}
			for who := range bearers {
				want, ok := in[who]
				switch {
				case ok:
				case who == "nobody", who == "deleted holder", who == "holder naming another account":
					want = http.StatusUnauthorized
				default:
					want = http.StatusForbidden
				}
				ask(rt, who, want)
			}
		}
		if named {
			require.NoError(t, f.as.SetServiceProcesses([]ServiceProcess{{Name: "pod", Kind: AgentKindKubernetes,
				Services: []ProcessService{{AccountID: f.adminAccount, Service: "podded"}}}}))
			f.as.SetServiceSignInVerifier(refuseEverySignIn{})
		}
		for _, rt := range openServiceRoutes {
			for who := range bearers {
				if named {
					ask(rt, who, http.StatusUnauthorized)
				} else {
					ask(rt, who, http.StatusServiceUnavailable)
				}
			}
		}
		for _, seed := range append(seeds, vaultSecretValue) {
			assert.NotContains(t, f.logs.all(), seed)
		}
	}
}

type refuseEverySignIn struct{}

func (refuseEverySignIn) VerifyServiceSignIn(context.Context, string, string) (string, error) {
	return "", errors.New("refused")
}

type tableCaller struct{ bearer, account string }

// TestNoServiceRouteIsATool: what a process does for itself, and every route
// that answers a credential or takes a capability, is offered to no
// assistant. What an administrator reads of them is, without a token in it,
// and so is taking a pairing token back, as an agent's.
func TestNoServiceRouteIsATool(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	tools := map[string]bool{
		"GET /api/v1/services/processes": true, "GET /api/v1/managed-agents": true, "GET /api/v1/services/pairing-tokens": true,
		"DELETE /api/v1/services/pairing-tokens/0123456789abcdef": include("DELETE", "/api/v1/pairing-tokens/0123456789abcdef"),
	}
	for _, rt := range append(slices.Clone(openServiceRoutes), serviceRoutes("ATENANT")...) {
		operation := rt.method + " " + rt.path
		assert.Equal(t, tools[operation], include(rt.method, rt.path), operation)
	}
}

// everyCaller makes one of each kind of caller and answers their bearers and
// the seeds that no answer may hold. named names the processes.
func (f *vaultFixture) everyCaller(t *testing.T, named bool) (map[string]tableCaller, []string) {
	t.Helper()
	st := f.as.Store()
	key := func(kind, account, publicKey, identity string) string {
		_, secret, err := st.addAPIKey(apiKeyRecord{Account: account, PublicKey: publicKey, Kind: kind, Identity: identity, Name: "table"}, 0)
		require.NoError(t, err)
		return secret
	}
	viewer := makeTokenTestUser(t, f.as, f.tenant, "viewer@tenant.example.com", []string{user.RoleViewer})
	agent, agentBearer := f.agentToken(t, f.tenant, "reader")
	_, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "managed", ManagedBy: "table", Kind: AgentKindHost, Roles: []string{user.RoleAdministrator}})
	require.NoError(t, err)
	managed, err := st.GetAgentByName(f.tenant, "managed")
	require.NoError(t, err)
	service, serviceToken := f.service(t, f.adminAccount, "outside", user.RoleAdministrator)
	plain, plainToken := f.service(t, f.adminAccount, "plain", user.RoleAdministrator)
	holder, holderToken := f.service(t, f.adminAccount, "holder")
	gone, goneToken := f.service(t, f.adminAccount, "gone")
	if named {
		require.NoError(t, f.as.SetServiceProcesses([]ServiceProcess{{Name: "table", Kind: AgentKindHost, Services: []ProcessService{
			{AccountID: f.adminAccount, Service: "plain"},
			{AccountID: f.adminAccount, Service: "holder", Capabilities: platformCapabilities()},
			{AccountID: f.adminAccount, Service: "gone", Capabilities: platformCapabilities()},
		}}}))
	}
	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/services/"+gone.ID, nil, t).status)
	return map[string]tableCaller{
		"nobody":                        {"", f.adminAccount},
		"super administrator":           {f.super.bearer, f.adminAccount},
		"super administrator's API key": {key(IdentityKindUser, f.adminAccount, f.super.user.PublicKey, f.super.user.ID), f.adminAccount},
		"administrator":                 {f.tenantAdmin.bearer, f.tenant},
		"administrator's API key":       {key(IdentityKindUser, f.tenant, f.tenantAdmin.user.PublicKey, f.tenantAdmin.user.ID), f.tenant},
		"member":                        {f.member.bearer, f.tenant},
		"viewer":                        {viewer.bearer, f.tenant},
		"agent":                         {agentBearer, f.tenant},
		"managed agent":                 {mintBearer(t, f.as, f.tenant, &managed.UserBase), f.tenant},
		"service":                       {serviceToken, f.adminAccount},
		"service's API key":             {key(IdentityKindService, f.adminAccount, service.PublicKey, service.ID), f.adminAccount},
		"process service":               {plainToken, f.adminAccount},
		"holder":                        {holderToken, f.adminAccount},
		"holder's API key":              {key(IdentityKindService, f.adminAccount, holder.PublicKey, holder.ID), f.adminAccount},
		"holder naming another account": {holderToken, f.tenant},
		"deleted holder":                {goneToken, f.adminAccount},
	}, []string{f.super.user.Seed, f.tenantAdmin.user.Seed, f.member.user.Seed, agent.Seed, managed.Seed, service.Seed, plain.Seed, holder.Seed, gone.Seed}
}
