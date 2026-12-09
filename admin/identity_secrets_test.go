package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/require"
)

// seedShape is an nkey seed: S, a key type and 56 base32 characters.
var seedShape = regexp.MustCompile(`S[OAUNCX][A-Z2-7]{56}`)

// routesAnsweringSecrets are the only routes that answer an identity's
// seed or JWT; none is a GET under /api/v1 but the first.
var routesAnsweringSecrets = map[string]bool{
	"GET /api/v1/servicecredentials/{accountName}/{serviceName}": true,
	"POST /api/v1/agents/configuration":                          true,
	"POST /api/v1/agents/pair":                                   true,
	"POST /api/v1/agents/signin":                                 true,
	"POST /api/v1/agents/renew":                                  true,
	"POST /api/v1/nodes/pair":                                    true,
	"POST /api/v1/users/me/credentials":                          true,
	"POST /api/v1/services/{id}/credentials":                     true,
}

// secretsIn names what in a JSON value is a secret for caller: a seed key at
// any depth, a string of a seed's shape, a sealed value as the store keeps
// it (enc2:), or a user JWT whose subject is not the caller.
func secretsIn(v any, at, caller string) []string {
	var found []string
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if k == "seed" {
				found = append(found, at+".seed")
			}
			found = append(found, secretsIn(e, at+"."+k, caller)...)
		}
	case []any:
		for i, e := range x {
			found = append(found, secretsIn(e, fmt.Sprintf("%s[%d]", at, i), caller)...)
		}
	case string:
		if seedShape.MatchString(x) {
			found = append(found, at+" (a seed)")
		}
		if sealFormat(x) != "" {
			found = append(found, at+" (a sealed value)")
		}
		if strings.Count(x, ".") == 2 {
			if c, err := jwt.DecodeUserClaims(x); err == nil && c.Subject != caller {
				found = append(found, at+" (another identity's JWT)")
			}
		}
	}
	return found
}

// TestIdentityRoutesAnswerNoSecrets (0019): every GET under /api/v1, the
// three creates, the sign-in and the redemption of an invitation answer no
// seed and no JWT but the caller's own, as a super administrator, a tenant's
// administrator and a member.
func TestIdentityRoutesAnswerNoSecrets(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-secrets")
	as.AddHandlers()
	require.NoError(t, as.EnableNodes())
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir()}))
	as.MountAssistantGateway(AssistantGatewayOptions{})
	st := as.Store()
	admin := as.AdminAccountID()

	super := makeTokenTestUser(t, as, admin, "super@example.com", []string{user.RoleAdministrator})
	tenantAdmin := makeTokenTestUser(t, as, tenant, "admin@tenant-secrets.example.com", []string{user.RoleAdministrator})
	member := makeTokenTestUser(t, as, tenant, "member@tenant-secrets.example.com", []string{user.RoleUser})
	for _, account := range []string{admin, tenant} {
		_, err := st.NewService(&user.UserConfig{AccountID: account, Name: "walk_service"})
		require.NoError(t, err)
		_, err = st.NewAgent(&user.UserConfig{AccountID: account, HostID: "walk-host", Hostname: "walk.example.com", Name: "walk"})
		require.NoError(t, err)
	}
	_, err := st.NewUser(&user.UserConfig{Email: "signin@tenant-secrets.example.com", Password: "signin-pass", AccountID: tenant, Roles: []string{user.RoleUser}})
	require.NoError(t, err)

	type caller struct {
		name, account string
		u             tokenTestUser
	}
	callers := []caller{{"super", admin, super}, {"tenant admin", tenant, tenantAdmin}, {"member", tenant, member}}

	send := func(method, path, account, authorization, body string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		if account != "" {
			r.Header.Set("X-Blackbox-AccountID", account)
		}
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	checked := 0
	check := func(route, callerName, callerKey string, rr *httptest.ResponseRecorder) {
		t.Helper()
		checked++
		body := rr.Body.Bytes()
		if m := seedShape.Find(body); m != nil {
			t.Errorf("%s as %s: a seed in the answer", route, callerName)
		}
		var v any
		if json.Unmarshal(body, &v) != nil {
			return
		}
		if found := secretsIn(v, "", callerKey); len(found) > 0 {
			t.Errorf("%s as %s (%d): %v", route, callerName, rr.Code, found)
		}
	}

	// Every GET under /api/v1, with each variable a value of the caller's
	// own records where one is at hand.
	var gets []string
	require.NoError(t, as.Router.Walk(func(r *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := r.GetPathTemplate()
		if err != nil || !strings.HasPrefix(tpl, "/api/v1/") {
			return nil
		}
		methods, err := r.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			// The document describes the credentials schemas; it is not an answer about an identity.
			if m == http.MethodGet && !routesAnsweringSecrets["GET "+tpl] && tpl != "/api/v1/openapi.json" {
				gets = append(gets, tpl)
			}
		}
		return nil
	}))
	sort.Strings(gets)
	require.Greater(t, len(gets), 60, "the walk reached the routes")
	for _, c := range callers {
		vars := map[string]string{
			"userID": c.u.user.ID, "accountID": c.account, "accountName": "tenant-secrets", "id": c.account + ":walk_service",
			"name": "walk", "kind": "nats", "key": "theme", "slug": "none", "invitation": "none", "identity": c.u.user.PublicKey,
		}
		for _, tpl := range gets {
			path := routeVar.ReplaceAllStringFunc(tpl, func(s string) string {
				name := routeVar.FindStringSubmatch(s)[1]
				if v, ok := vars[name]; ok {
					return url.PathEscape(v)
				}
				return "walkvalue"
			})
			check("GET "+tpl, c.name, c.u.user.PublicKey, send(http.MethodGet, path, c.account, "Bearer "+c.u.bearer, ""))
			if strings.Contains(tpl, "/users/") || tpl == "/api/v1/users" || tpl == "/api/v1/services" || tpl == "/api/v1/agents" {
				q := path + "?account_id=" + tenant
				check("GET "+tpl+"?account_id", c.name, c.u.user.PublicKey, send(http.MethodGet, q, c.account, "Bearer "+c.u.bearer, ""))
			}
		}
	}

	// The three creates.
	rr := send(http.MethodPost, "/api/v1/users", tenant, "Bearer "+tenantAdmin.bearer, `{"email":"created@tenant-secrets.example.com","password":"pw","roles":["user"]}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	check("POST /api/v1/users", "tenant admin", tenantAdmin.user.PublicKey, rr)
	rr = send(http.MethodPost, "/api/v1/services", admin, "Bearer "+super.bearer, `{"name":"created_service","account_id":"`+admin+`"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	check("POST /api/v1/services", "super", super.user.PublicKey, rr)
	rr = send(http.MethodPost, "/api/v1/agents", admin, "Bearer "+super.bearer, `{"host_id":"created-host","hostname":"created.example.com","account_id":"`+admin+`"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	check("POST /api/v1/agents", "super", super.user.PublicKey, rr)

	// The sign-in, whose token is the caller's own.
	signer, err := st.GetUserByID(tenant, tenant+":signin@tenant-secrets.example.com")
	require.NoError(t, err)
	rr = send(http.MethodGet, "/api/v1/login", "", basicAuthorization("signin@tenant-secrets.example.com", "signin-pass"), "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	check("GET /api/v1/login", "the signer", signer.PublicKey, rr)

	// The redemption of an invitation.
	rr = send(http.MethodPost, "/api/v1/invitations", tenant, "Bearer "+tenantAdmin.bearer, `{"email":"invited@tenant-secrets.example.com"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var inv user.Invitation
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &inv))
	rr = send(http.MethodPost, "/api/v1/invitations/redeem", "", "", `{"token":"`+inv.Token+`","password":"pw-invited"}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	invited, err := st.GetUserByID(tenant, tenant+":invited@tenant-secrets.example.com")
	require.NoError(t, err)
	check("POST /api/v1/invitations/redeem", "the invited", invited.PublicKey, rr)

	t.Logf("%d answers checked", checked)
}
