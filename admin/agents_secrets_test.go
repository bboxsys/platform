package admin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The value every test writes into a secret; it must never appear in a
// log line, a management view or an audit record.
const vaultSecretValue = "s3cr3t-value-never-shown"

type vaultFixture struct {
	as                 *AdminServer
	logs               *logCapture
	adminAccount       string
	tenant, other      string
	super, tenantAdmin tokenTestUser
	member, otherAdmin tokenTestUser
}

// testIntermediate is an intermediate CA made in memory.
func testIntermediate(t *testing.T) *pki.Intermediate {
	t.Helper()
	ca, err := pki.NewCA("test-root", "test")
	require.NoError(t, err)
	cert, key, err := ca.NewIntermediateX509Certificate("test-intermediate", []string{"test-intermediate"}, nil)
	require.NoError(t, err)
	return &pki.Intermediate{CA: ca.Certificate, Certificate: cert, PrivateKey: key, Org: "test"}
}

func newVaultFixture(t *testing.T) *vaultFixture {
	t.Helper()
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	f := &vaultFixture{as: as, logs: &logCapture{}, adminAccount: as.AdminAccountID()}
	as.Logger.AttachPublisher(f.logs, "admin_server", 0)
	f.tenant = makeAccount(t, as, "tenant")
	f.other = makeAccount(t, as, "other")
	as.AddHandlers()
	as.intermediateCA = testIntermediate(t)
	require.NoError(t, as.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		"controller_service": {Kind: "controller_service", URL: "tls://controller.example.com:4222"},
		"admin_service":      {Kind: "admin_service", URL: "https://admin.example.com"},
	}))
	f.super = makeTokenTestUser(t, as, f.adminAccount, "root@admin.example.com", []string{user.RoleAdministrator})
	f.tenantAdmin = makeTokenTestUser(t, as, f.tenant, "admin@tenant.example.com", []string{user.RoleAdministrator})
	f.member = makeTokenTestUser(t, as, f.tenant, "member@tenant.example.com", []string{user.RoleUser})
	f.otherAdmin = makeTokenTestUser(t, as, f.other, "admin@other.example.com", []string{user.RoleAdministrator})
	return f
}

// agentToken registers an unmanaged agent in the account and returns it
// with a bearer for it.
func (f *vaultFixture) agentToken(t *testing.T, account, name string) (*user.Agent, string) {
	t.Helper()
	a, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: account, HostID: name, Hostname: name + ".example.com", Name: name})
	require.NoError(t, err)
	return a, f.bearerFor(t, account, a)
}

func (f *vaultFixture) bearerFor(t *testing.T, account string, a *user.Agent) string {
	t.Helper()
	kp, err := f.as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	tok, err := a.IssueToken(kp, nil, time.Now().Add(time.Hour))
	require.NoError(t, err)
	return tok
}

type vaultReply struct {
	status int
	body   []byte
}

func (r vaultReply) decode(t *testing.T, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(r.body, v), string(r.body))
}

// do sends a request through the admin's whole handler chain. An empty
// account sends no account header; an empty bearer no Authorization.
func (f *vaultFixture) do(t *testing.T, bearer, account, method, path string, body any) vaultReply {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	if account != "" {
		r.Header.Set("X-Blackbox-AccountID", account)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return vaultReply{status: rr.Code, body: rr.Body.Bytes()}
}

func (f *vaultFixture) as_(u tokenTestUser, account, method, path string, body any, t *testing.T) vaultReply {
	t.Helper()
	return f.do(t, u.bearer, account, method, path, body)
}

// noLeak fails when any of the strings is in the logs or the bodies.
func (f *vaultFixture) noLeak(t *testing.T, secrets []string, bodies ...[]byte) {
	t.Helper()
	all := f.logs.all()
	for _, b := range bodies {
		all += "\n" + string(b)
	}
	for _, s := range secrets {
		if s != "" {
			assert.NotContains(t, all, s)
		}
	}
}

func errorBody(t *testing.T, r vaultReply) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	r.decode(t, &e)
	return e.Error
}

// ---- Managed agents ---------------------------------------------------------

func TestManagedAgents(t *testing.T) {
	f := newVaultFixture(t)
	const by = "BrianAgent brian/reader"

	st, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: by, Kind: AgentKindKubernetes, Roles: []string{user.RoleUser}, Secrets: []string{"db", "db", "api"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"api", "db"}, st.Secrets)
	assert.Equal(t, []string{"api", "db"}, st.MissingSecrets)
	assert.False(t, st.Paired)
	assert.NotEmpty(t, st.PublicKey)

	// A secret written later is granted to the managed agent at once.
	r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": vaultSecretValue}}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var view SecretView
	r.decode(t, &view)
	require.Len(t, view.Grants, 1)
	assert.Equal(t, st.PublicKey, view.Grants[0].Identity)
	assert.Equal(t, "reader", view.Grants[0].Name)
	assert.Equal(t, by, view.Grants[0].ManagedBy)

	// Its grants and the agent itself are read-only to the console.
	r = f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db/grants/"+st.PublicKey, map[string]any{}, t)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Equal(t, "managed by "+by, errorBody(t, r))
	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/secrets/db/grants/"+st.PublicKey, nil, t)
	assert.Equal(t, http.StatusConflict, r.status)

	adminSide, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.adminAccount, Name: "ops", ManagedBy: by, Kind: AgentKindHost})
	require.NoError(t, err)
	agent, err := f.as.Store().GetAgentByName(f.adminAccount, "ops")
	require.NoError(t, err)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+agent.HostID, nil, t)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Equal(t, "managed by "+by, errorBody(t, r))
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents/configuration", user.AgentConfigurationOptions{AccountID: f.adminAccount, HostID: agent.HostID, Hostname: "h"}, t)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.NotEmpty(t, adminSide.PublicKey)

	// The list: an account administrator sees their account, a super
	// administrator every account, anyone else nothing.
	var states []ManagedAgentState
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/managed-agents", nil, t).decode(t, &states)
	require.Len(t, states, 1)
	assert.Equal(t, "reader", states[0].Name)
	assert.Equal(t, []string{"api"}, states[0].MissingSecrets)
	f.as_(f.super, f.adminAccount, "GET", "/api/v1/managed-agents", nil, t).decode(t, &states)
	assert.Len(t, states, 2)
	f.as_(f.otherAdmin, f.other, "GET", "/api/v1/managed-agents", nil, t).decode(t, &states)
	assert.Empty(t, states)
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "GET", "/api/v1/managed-agents", nil, t).status)
	_, agentBearer := f.agentToken(t, f.tenant, "worker")
	assert.Equal(t, http.StatusForbidden, f.do(t, agentBearer, f.tenant, "GET", "/api/v1/managed-agents", nil).status)

	// Applying again drops the grants it no longer lists and changes roles.
	st2, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: by, Kind: AgentKindKubernetes, Roles: []string{user.RoleAdministrator}, Secrets: []string{"api"}})
	require.NoError(t, err)
	assert.Equal(t, st.PublicKey, st2.PublicKey, "the identity is kept")
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db", nil, t).decode(t, &view)
	assert.Empty(t, view.Grants)
	reader, err := f.as.Store().GetAgentByName(f.tenant, "reader")
	require.NoError(t, err)
	assert.Equal(t, []string{user.RoleAdministrator}, reader.Roles)
	assert.Empty(t, reader.Token, "no token is stored")
	assert.True(t, reader.Claims.Tags.Contains(user.RoleAdministrator), "the next JWT carries the role")

	// Names: unique per account, a DNS label, an unmanaged agent's name
	// cannot be taken over.
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "worker", ManagedBy: by, Kind: AgentKindHost})
	assert.ErrorIs(t, err, ErrAgentNameTaken)
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "Bad_Name", ManagedBy: by, Kind: AgentKindHost})
	assert.ErrorIs(t, err, ErrAgentNameInvalid)
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "x", ManagedBy: by, Kind: "vm"})
	assert.Error(t, err)
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "x", Kind: AgentKindHost})
	assert.Error(t, err)

	all, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	assert.Len(t, all, 2)

	// Deleting: an unmanaged one is refused, a missing one is no error, a
	// managed one goes with its grants and pairing tokens.
	assert.ErrorIs(t, f.as.DeleteManagedAgent(f.tenant, "worker"), ErrAgentNotManaged)
	assert.NoError(t, f.as.DeleteManagedAgent(f.tenant, "nobody"))
	require.NoError(t, f.as.DeleteManagedAgent(f.tenant, "reader"))
	_, err = f.as.Store().GetAgentByName(f.tenant, "reader")
	assert.Error(t, err)
	assert.Empty(t, f.as.grantedSecrets(f.tenant, st.PublicKey))
	f.noLeak(t, []string{vaultSecretValue})
}

func TestConsoleAgentRoutes(t *testing.T) {
	f := newVaultFixture(t)
	worker, workerBearer := f.agentToken(t, f.tenant, "worker")
	_, _ = f.agentToken(t, f.other, "elsewhere")

	// An account administrator lists their own account's agents, with
	// names and last_seen; a member may not.
	f.as.Store().touchAgent(f.tenant, worker.PublicKey)
	var agents []user.Agent
	r := f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/agents", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &agents)
	require.Len(t, agents, 1)
	assert.Equal(t, "worker", agents[0].Name)
	assert.False(t, agents[0].LastSeen.IsZero())
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "GET", "/api/v1/agents", nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/agents", nil).status)
	assert.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/services", nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "GET", "/api/v1/services", nil, t).status)
	// Writes stay with super admins.
	assert.Equal(t, http.StatusForbidden, f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/agents/worker", nil, t).status)

	// Console registration names agents uniquely.
	body := user.UserConfig{AccountID: f.adminAccount, HostID: "h1", Hostname: "Build Host.example.com"}
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents", body, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var a user.Agent
	r.decode(t, &a)
	assert.Equal(t, "build-host-example-com", a.Name)
	body.HostID = "h2"
	f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents", body, t).decode(t, &a)
	assert.Equal(t, "build-host-example-com-2", a.Name)
	body.HostID, body.Name = "h3", "build-host-example-com"
	assert.Equal(t, http.StatusConflict, f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents", body, t).status)
	body.Name = "No Good"
	assert.Equal(t, http.StatusBadRequest, f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents", body, t).status)

	// Deleting an unmanaged agent deletes its grants.
	r = f.as_(f.super, f.adminAccount, "PUT", "/api/v1/secrets/s?account_id="+f.tenant, map[string]any{"values": map[string]string{"k": vaultSecretValue}}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/s/grants/"+worker.PublicKey, map[string]any{}, t).status)
	require.NoError(t, f.as.deleteAgentData(f.tenant, worker))
	assert.Empty(t, f.as.grantedSecrets(f.tenant, worker.PublicKey))
}

// ---- Pairing ----------------------------------------------------------------

func TestPairing(t *testing.T) {
	f := newVaultFixture(t)

	// Minting: account administrators, for their own account; a super
	// administrator for any with account_id.
	r := f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "build-1"}, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var tok PairingToken
	r.decode(t, &tok)
	require.True(t, strings.HasPrefix(tok.Token, PairingTokenPrefix))
	assert.Equal(t, "build-1", tok.Agent)
	assert.Equal(t, f.tenantAdmin.user.ID, tok.CreatedBy)
	assert.WithinDuration(t, time.Now().Add(time.Hour), tok.ExpiresAt, time.Minute)
	u, account, secret, err := ParsePairingToken(tok.Token)
	require.NoError(t, err)
	assert.Equal(t, "https://admin.example.com", u)
	assert.Equal(t, f.tenant, account)
	raw, _ := base64.RawURLEncoding.DecodeString(secret)
	assert.Len(t, raw, 32)

	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "x"}, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "x", "ttl_minutes": 1441}, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "X_1"}, t).status)
	r = f.as_(f.super, f.adminAccount, "POST", "/api/v1/pairing-tokens?account_id="+f.tenant, map[string]any{"agent": "build-2", "ttl_minutes": 5}, t)
	require.Equal(t, http.StatusCreated, r.status)
	var tok2 PairingToken
	r.decode(t, &tok2)
	_, account, _, _ = ParsePairingToken(tok2.Token)
	assert.Equal(t, f.tenant, account)
	// account_id is ignored for an account administrator.
	r = f.as_(f.otherAdmin, f.other, "POST", "/api/v1/pairing-tokens?account_id="+f.tenant, map[string]any{"agent": "o"}, t)
	require.Equal(t, http.StatusCreated, r.status)
	var tok3 PairingToken
	r.decode(t, &tok3)
	_, account, _, _ = ParsePairingToken(tok3.Token)
	assert.Equal(t, f.other, account)

	// The list has no token.
	r = f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/pairing-tokens", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.NotContains(t, string(r.body), secret)
	var list []PairingToken
	r.decode(t, &list)
	assert.Len(t, list, 2)
	for _, p := range list {
		assert.Empty(t, p.Token)
	}
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "GET", "/api/v1/pairing-tokens", nil, t).status)

	// Pairing: the first answer spends the token.
	r = f.do(t, "", f.tenant, "POST", "/api/v1/agents/pair", map[string]any{"token": tok.Token, "hostname": "build-1.example.com", "host_id": "hid-1"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ac user.AgentConfiguration
	r.decode(t, &ac)
	assert.Equal(t, "build-1", ac.Name)
	assert.Equal(t, AgentKindHost, ac.Kind)
	assert.Equal(t, f.tenant, ac.AccountID)
	assert.NotEmpty(t, ac.Seed)
	assert.NotEmpty(t, ac.Certificate)
	assert.NotEmpty(t, ac.CA)
	assert.WithinDuration(t, time.Now().Add(HostJWTLifetime), ac.JWTExpiresAt, time.Minute)
	claims, err := jwt.DecodeUserClaims(ac.JWT)
	require.NoError(t, err)
	assert.Equal(t, ac.JWTExpiresAt.Unix(), claims.Expires)
	assert.Equal(t, []user.Transport{
		{Kind: user.TransportNATS, URL: "tls://controller.example.com:4222"},
		{Kind: user.TransportHTTPS, URL: "https://admin.example.com"},
	}, ac.Transports)
	assert.Equal(t, "https://admin.example.com", ac.AdminURL)
	paired, err := f.as.Store().GetAgentByName(f.tenant, "build-1")
	require.NoError(t, err)
	assert.Equal(t, "hid-1", paired.HostID)
	assert.False(t, f.as.Store().agentLastSeen(f.tenant, paired.PublicKey).IsZero())

	// Spent, wrong and expired tokens get the same answer.
	refused := f.do(t, "", f.tenant, "POST", "/api/v1/agents/pair", map[string]any{"token": tok.Token, "hostname": "h"})
	assert.Equal(t, http.StatusUnauthorized, refused.status)
	assert.Equal(t, errPairingTokenInvalid, errorBody(t, refused))
	wrong, _ := json.Marshal(pairingPayload{U: u, A: f.tenant, S: "nope"})
	r = f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": PairingTokenPrefix + base64.RawURLEncoding.EncodeToString(wrong)})
	assert.Equal(t, refused, r)
	r = f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": "garbage"})
	assert.Equal(t, refused, r)
	// A token presented with another account's header.
	r = f.do(t, "", f.other, "POST", "/api/v1/agents/pair", map[string]any{"token": tok2.Token})
	assert.Equal(t, refused, r)
	var rec pairingRecord
	_, _, s2, _ := ParsePairingToken(tok2.Token)
	require.NoError(t, f.as.Store().GetScoped(f.tenant, pairingPrefix, tok2.ID, &rec))
	rec.ExpiresAt = time.Now().Add(-time.Second)
	require.NoError(t, f.as.Store().PutScoped(f.tenant, pairingPrefix, rec.ID, rec))
	r = f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": tok2.Token})
	assert.Equal(t, refused, r)

	// A managed host agent pairs as itself, over the agent endpoints.
	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		EndpointAgentNATS:      {Kind: EndpointAgentNATS, URL: "tls://nats.example.com:443"},
		EndpointAgentWebsocket: {Kind: EndpointAgentWebsocket, URL: "wss://ws.example.com:443"},
		EndpointAgentHTTPS:     {Kind: EndpointAgentHTTPS, URL: "https://agents.example.com"},
	}))
	managed, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "edge", ManagedBy: "BrianAgent brian/edge", Kind: AgentKindHost})
	require.NoError(t, err)
	r = f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "edge"}, t)
	require.Equal(t, http.StatusCreated, r.status)
	r.decode(t, &tok)
	u, _, _, _ = ParsePairingToken(tok.Token)
	assert.Equal(t, "https://agents.example.com", u)
	r = f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": tok.Token, "hostname": "edge.example.com"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &ac)
	assert.Equal(t, "edge", ac.Name)
	assert.Equal(t, managed.PublicKey, mustPublicKey(t, ac.Seed))
	assert.Equal(t, []user.Transport{
		{Kind: user.TransportNATS, URL: "tls://nats.example.com:443", HandshakeFirst: true},
		{Kind: user.TransportWebsocket, URL: "wss://ws.example.com:443"},
		{Kind: user.TransportHTTPS, URL: "https://agents.example.com"},
	}, ac.Transports)
	assert.Equal(t, "https://agents.example.com", ac.AdminURL)
	states, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	assert.True(t, states[0].Paired)

	// A managed kubernetes agent signs in; it never pairs.
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: "BrianAgent brian/pod", Kind: AgentKindKubernetes})
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "pod"}, t).status)

	// Deleting a token.
	var del map[string]any
	f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/pairing-tokens/"+tok3.ID, nil, t).decode(t, &del)
	assert.Equal(t, false, del["deleted"], "another account's token is not found")
	r = f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "later"}, t)
	r.decode(t, &tok)
	f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/pairing-tokens/"+tok.ID, nil, t).decode(t, &del)
	assert.Equal(t, true, del["deleted"])
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": tok.Token}).status)

	f.noLeak(t, []string{secret, s2, tok.Token, tok2.Token})
}

func mustPublicKey(t *testing.T, seed string) string {
	t.Helper()
	kp, err := nkeys.FromSeed([]byte(seed))
	require.NoError(t, err)
	pk, err := kp.PublicKey()
	require.NoError(t, err)
	return pk
}

// ---- Sign-in and renewal ----------------------------------------------------

type fakeVerifier struct {
	account, name string
}

func (v fakeVerifier) VerifySignIn(_ context.Context, kind, credential string) (string, string, error) {
	if kind != AgentKindKubernetes || credential != "good-credential" {
		return "", "", errors.New("refused: " + credential)
	}
	return v.account, v.name, nil
}

// verifierFunc is a SignInVerifier of one function.
type verifierFunc func(credential string) (string, string, error)

func (v verifierFunc) VerifySignIn(_ context.Context, _, credential string) (string, string, error) {
	return v(credential)
}

// TestASignInTheVerifierCannotJudgeIsNoRefusal: ErrSignInUnavailable, wrapped
// or not, is a 503 with a Retry-After; any other error stays the one 401. No
// answer and no log line says why, or holds the credential.
func TestASignInTheVerifierCannotJudgeIsNoRefusal(t *testing.T) {
	f := newVaultFixture(t)
	const credential = "a-credential-of-a-pod"
	for name, c := range map[string]struct {
		err    error
		status int
		body   string
		retry  string
	}{
		"unavailable":          {ErrSignInUnavailable, http.StatusServiceUnavailable, "sign-in is not available now", "5"},
		"unavailable, wrapped": {fmt.Errorf("the cluster did not judge %s: %w", credential, ErrSignInUnavailable), http.StatusServiceUnavailable, "sign-in is not available now", "5"},
		"refused":              {errors.New("refused " + credential), http.StatusUnauthorized, errSignInRefused, ""},
		"timed out":            {context.DeadlineExceeded, http.StatusUnauthorized, errSignInRefused, ""},
	} {
		f.as.SetSignInVerifier(verifierFunc(func(string) (string, string, error) { return "", "", c.err }))
		r := httptest.NewRequest(http.MethodPost, "/api/v1/agents/signin", strings.NewReader(`{"kind":"kubernetes","credential":"`+credential+`"}`))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		assert.Equal(t, c.status, rr.Code, name)
		assert.JSONEq(t, `{"error":"`+c.body+`"}`, rr.Body.String(), name)
		assert.Equal(t, c.retry, rr.Header().Get("Retry-After"), name)
	}
	time.Sleep(50 * time.Millisecond)
	f.noLeak(t, []string{credential, "did not judge"})
}

func TestSignInAndRenew(t *testing.T) {
	f := newVaultFixture(t)
	body := map[string]any{"kind": "kubernetes", "credential": "good-credential"}

	r := f.do(t, "", "", "POST", "/api/v1/agents/signin", body)
	assert.Equal(t, http.StatusUnauthorized, r.status, "no verifier")
	assert.Equal(t, errSignInRefused, errorBody(t, r))

	pod, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: "BrianAgent brian/pod", Kind: AgentKindKubernetes, Secrets: []string{"db"}})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"k": vaultSecretValue}}, t).status)
	f.as.SetSignInVerifier(fakeVerifier{account: f.tenant, name: "pod"})

	r = f.do(t, "", "", "POST", "/api/v1/agents/signin", body)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ac user.AgentConfiguration
	r.decode(t, &ac)
	assert.Equal(t, "pod", ac.Name)
	assert.Equal(t, AgentKindKubernetes, ac.Kind)
	assert.Equal(t, []string{"db"}, ac.Secrets)
	assert.Equal(t, pod.PublicKey, mustPublicKey(t, ac.Seed))
	assert.WithinDuration(t, time.Now().Add(KubernetesJWTLifetime), ac.JWTExpiresAt, time.Minute)
	assert.Equal(t, []user.Transport{
		{Kind: user.TransportNATS, URL: "tls://controller.example.com:4222"},
		{Kind: user.TransportHTTPS, URL: "https://admin.example.com"},
	}, ac.Transports)

	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]any{"kind": "kubernetes", "credential": "bad"}).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]any{"kind": "host", "credential": "good-credential"}).status)
	_, _ = f.agentToken(t, f.tenant, "plain")
	f.as.SetSignInVerifier(fakeVerifier{account: f.tenant, name: "plain"})
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/signin", body).status, "an unmanaged agent does not sign in")

	// The session JWT is a bearer: it reads granted secrets. It does not
	// renew, with or without a proof of the seed: the pod signs in again.
	podJWT := ac.JWT
	r = f.do(t, podJWT, f.tenant, "GET", "/api/v1/secrets/db/value", nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, podJWT, f.tenant, "POST", "/api/v1/agents/renew", nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, podJWT, f.tenant, "POST", "/api/v1/agents/renew", renewProofOf(t, ac.Seed, pod.PublicKey, time.Now())).status)

	// Proof of the seed renews a paired host, not a kubernetes agent.
	host, _ := f.agentToken(t, f.tenant, "host-1")
	proof := func(seed, pk string, at time.Time) RenewProof { return renewProofOf(t, seed, pk, at) }
	var renewed RenewResponse
	p := proof(host.Seed, host.PublicKey, time.Now())
	r = f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", p)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &renewed)
	assert.WithinDuration(t, time.Now().Add(HostJWTLifetime), renewed.JWTExpiresAt, time.Minute)
	claims, err := jwt.DecodeUserClaims(renewed.JWT)
	require.NoError(t, err)
	assert.Equal(t, host.PublicKey, claims.Subject)

	r = f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", p)
	assert.Equal(t, http.StatusUnauthorized, r.status, "a proof is used once")
	assert.Equal(t, errRenewalRefused, errorBody(t, r))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", proof(host.Seed, host.PublicKey, time.Now().Add(-10*time.Minute))).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/renew", proof(host.Seed, host.PublicKey, time.Now().Add(time.Second))).status, "the account header is needed")
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", proof(ac.Seed, pod.PublicKey, time.Now().Add(3*time.Second))).status)
	other, _ := f.agentToken(t, f.tenant, "host-2")
	forged := proof(other.Seed, host.PublicKey, time.Now().Add(2*time.Second))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", forged).status)

	// A deleted agent's bearer stops at once.
	require.NoError(t, f.as.DeleteManagedAgent(f.tenant, "pod"))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, podJWT, f.tenant, "GET", "/api/v1/agents/me/secrets", nil).status)
	f.noLeak(t, []string{"good-credential", vaultSecretValue})
}

// renewProofOf is the RenewProof an agent sends: the seed's signature of
// renew:{pk}:{at}.
func renewProofOf(t *testing.T, seed, pk string, at time.Time) RenewProof {
	t.Helper()
	kp, err := nkeys.FromSeed([]byte(seed))
	require.NoError(t, err)
	ts := at.UTC().Format(time.RFC3339Nano)
	sig, err := kp.Sign(RenewProofMessage(pk, ts))
	require.NoError(t, err)
	return RenewProof{PublicKey: pk, At: ts, Signature: base64.RawURLEncoding.EncodeToString(sig)}
}

// TestRenewBearerAloneRefused: a host's bearer renews only beside a valid
// proof of its own seed, and five renewals chained by bearer alone renew
// nothing.
func TestRenewBearerAloneRefused(t *testing.T) {
	f := newVaultFixture(t)
	host, bearer := f.agentToken(t, f.tenant, "host-1")
	other, _ := f.agentToken(t, f.tenant, "host-2")

	token := bearer
	ok := 0
	for range 5 {
		r := f.do(t, token, f.tenant, "POST", "/api/v1/agents/renew", nil)
		if r.status == http.StatusOK {
			ok++
			var renewed RenewResponse
			r.decode(t, &renewed)
			token = renewed.JWT
			continue
		}
		assert.Equal(t, http.StatusUnauthorized, r.status)
		assert.Equal(t, errRenewalRefused, errorBody(t, r))
	}
	assert.Zero(t, ok, "renewals by bearer alone")

	refused := map[string]any{
		"an empty object":               map[string]any{},
		"another agent's proof":         renewProofOf(t, other.Seed, other.PublicKey, time.Now()),
		"a proof signed by another key": renewProofOf(t, other.Seed, host.PublicKey, time.Now()),
		"an old proof":                  renewProofOf(t, host.Seed, host.PublicKey, time.Now().Add(-10*time.Minute)),
	}
	for name, body := range refused {
		assert.Equal(t, http.StatusUnauthorized, f.do(t, bearer, f.tenant, "POST", "/api/v1/agents/renew", body).status, name)
	}
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "not-a-jwt", f.tenant, "POST", "/api/v1/agents/renew", renewProofOf(t, host.Seed, host.PublicKey, time.Now())).status, "a bearer that does not authenticate")

	// With its proof the bearer renews, five times in a row; a proof is
	// used once.
	token = bearer
	for i := range 5 {
		p := renewProofOf(t, host.Seed, host.PublicKey, time.Now())
		r := f.do(t, token, f.tenant, "POST", "/api/v1/agents/renew", p)
		require.Equal(t, http.StatusOK, r.status, "renewal %d: %s", i+1, r.body)
		var renewed RenewResponse
		r.decode(t, &renewed)
		claims, err := jwt.DecodeUserClaims(renewed.JWT)
		require.NoError(t, err)
		assert.Equal(t, host.PublicKey, claims.Subject)
		token = renewed.JWT
		assert.Equal(t, http.StatusUnauthorized, f.do(t, token, f.tenant, "POST", "/api/v1/agents/renew", p).status, "replay %d", i+1)
	}
}

// TestOlderAgentFallsBackToProof: an agent before v0.17.0 renews by bearer
// alone, is refused, and renews with the proof alone over HTTPS, as its
// client does on a 401.
func TestOlderAgentFallsBackToProof(t *testing.T) {
	f := newVaultFixture(t)
	host, bearer := f.agentToken(t, f.tenant, "host-1")

	r := f.do(t, bearer, f.tenant, "POST", "/api/v1/agents/renew", nil)
	require.Equal(t, http.StatusUnauthorized, r.status)
	r = f.do(t, "", f.tenant, "POST", "/api/v1/agents/renew", renewProofOf(t, host.Seed, host.PublicKey, time.Now()))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var renewed RenewResponse
	r.decode(t, &renewed)
	assert.WithinDuration(t, time.Now().Add(HostJWTLifetime), renewed.JWTExpiresAt, time.Minute)
}

// ---- Secrets ----------------------------------------------------------------

func TestSecrets(t *testing.T) {
	f := newVaultFixture(t)
	worker, workerBearer := f.agentToken(t, f.tenant, "worker")
	_, idleBearer := f.agentToken(t, f.tenant, "idle")
	_, foreignBearer := f.agentToken(t, f.other, "foreign")
	svc, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "svc"})
	require.NoError(t, err)

	// Rotation notices go out on the account's collector connection.
	srv := startTestNATS(t)
	mc, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{f.tenant: mc}}
	notices := make(chan *nats.Msg, 8)
	sub, err := natsConnect(t, srv).ChanSubscribe("secrets.rotated.>", notices)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	time.Sleep(50 * time.Millisecond)

	values := map[string]string{"password": vaultSecretValue, "user": "app"}
	r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"description": "the database", "values": values}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var view SecretView
	r.decode(t, &view)
	assert.Equal(t, 1, view.Version)
	assert.Equal(t, []string{"password", "user"}, view.Keys)
	assert.Equal(t, "the database", view.Description)
	assert.Equal(t, f.tenantAdmin.user.ID, view.UpdatedBy)
	assert.NotContains(t, string(r.body), vaultSecretValue)
	select {
	case m := <-notices:
		assert.Equal(t, "secrets.rotated.db", m.Subject)
		assert.JSONEq(t, `{"name":"db","version":1}`, string(m.Data))
	case <-time.After(2 * time.Second):
		t.Fatal("no rotation notice")
	}

	// Bad input.
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/Bad_Name", map[string]any{}, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/x", map[string]any{"values": map[string]string{"Bad Key": "v"}}, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/x", map[string]any{"values": map[string]string{"k": strings.Repeat("a", 64<<10+1)}}, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/x", map[string]any{"values": map[string]string{}}, t).status)

	// Who manages: the account's administrators, a super administrator
	// with account_id; not a member, an agent or another account.
	assert.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db", nil, t).status)
	assert.Equal(t, http.StatusOK, f.as_(f.super, f.adminAccount, "GET", "/api/v1/secrets/db?account_id="+f.tenant, nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "GET", "/api/v1/secrets/db", nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "GET", "/api/v1/secrets?account_id=nope", nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.otherAdmin, f.other, "GET", "/api/v1/secrets/db?account_id="+f.tenant, nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "GET", "/api/v1/secrets", nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"k": "v"}}, t).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets", nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "GET", "/api/v1/secrets", nil).status)
	var list []SecretView
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets", nil, t).decode(t, &list)
	require.Len(t, list, 1)
	f.as_(f.otherAdmin, f.other, "GET", "/api/v1/secrets", nil, t).decode(t, &list)
	assert.Empty(t, list)

	// Grants: agents and services of the account, never a person.
	r = f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db/grants/"+worker.PublicKey, map[string]any{}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &view)
	require.Len(t, view.Grants, 1)
	assert.Equal(t, "worker", view.Grants[0].Name)
	assert.Empty(t, view.Grants[0].ManagedBy)
	assert.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db/grants/"+svc.PublicKey, nil, t).status)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db/grants/"+f.member.user.PublicKey, nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db/grants/UNKNOWN", nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/none/grants/"+worker.PublicKey, nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.as_(f.member, f.tenant, "PUT", "/api/v1/secrets/db/grants/"+worker.PublicKey, nil, t).status)

	// Reading values: only a granted identity; no grant and no secret are
	// the same 404.
	r = f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var got SecretValue
	r.decode(t, &got)
	assert.Equal(t, values, got.Values)
	assert.Equal(t, 1, got.Version)
	notFound := f.do(t, idleBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil)
	assert.Equal(t, http.StatusNotFound, notFound.status)
	assert.Equal(t, errSecretNotFound, errorBody(t, notFound))
	assert.Equal(t, notFound, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/none/value", nil))
	assert.Equal(t, notFound, f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db/value", nil, t), "an administrator never reads a value")
	assert.Equal(t, http.StatusUnauthorized, f.do(t, foreignBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil).status)
	assert.Equal(t, notFound, f.do(t, foreignBearer, f.other, "GET", "/api/v1/secrets/db/value", nil))
	assert.False(t, f.as.Store().agentLastSeen(f.tenant, worker.PublicKey).IsZero())

	// Rotation keeps the previous version readable for the overlap.
	values2 := map[string]string{"password": vaultSecretValue + "-2", "user": "app"}
	r = f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": values2}, t)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &view)
	assert.Equal(t, 2, view.Version)
	require.Len(t, view.Versions, 2)
	assert.Equal(t, 2, view.Versions[0].Version)
	assert.Nil(t, view.Versions[0].ReadableUntil)
	require.NotNil(t, view.Versions[1].ReadableUntil)
	assert.WithinDuration(t, time.Now().Add(DefaultSecretOverlap), *view.Versions[1].ReadableUntil, time.Minute)
	select {
	case m := <-notices:
		assert.JSONEq(t, `{"name":"db","version":2}`, string(m.Data))
	case <-time.After(2 * time.Second):
		t.Fatal("no rotation notice")
	}
	f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil).decode(t, &got)
	assert.Equal(t, values2, got.Values)
	f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value?version=1", nil).decode(t, &got)
	assert.Equal(t, values, got.Values)
	assert.Equal(t, http.StatusNotFound, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value?version=7", nil).status)
	f.as.SetSecretOverlap(time.Nanosecond)
	assert.Equal(t, http.StatusNotFound, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value?version=1", nil).status)
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db", nil, t).decode(t, &view)
	assert.Len(t, view.Versions, 1)
	f.as.SetSecretOverlap(0)
	assert.Equal(t, DefaultSecretOverlap, f.as.overlap())

	// The caller's own list.
	var mine []GrantedSecret
	f.do(t, workerBearer, f.tenant, "GET", "/api/v1/agents/me/secrets", nil).decode(t, &mine)
	assert.Equal(t, []GrantedSecret{{Name: "db", Version: 2}}, mine)
	f.do(t, idleBearer, f.tenant, "GET", "/api/v1/agents/me/secrets", nil).decode(t, &mine)
	assert.Empty(t, mine)

	// Over the NATS bridge (served on the account's collector connection)
	// the audit says nats.
	require.NoError(t, f.as.StartNATSAPI(NATSAPIOptions{}))
	api := natsapi.NewClient(natsConnect(t, srv))
	req, err := natsapi.NewRequest(context.Background(), "GET", AdminNATSService, "/api/v1/secrets/db/value", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+workerBearer)
	resp, err := api.Do(req)
	require.NoError(t, err)
	rawNATS, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(rawNATS))

	// Imports write only what changed.
	v, changed, err := f.as.ImportSecret(f.tenant, "db", "", values2, "file")
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, 2, v)
	v, changed, err = f.as.ImportSecret(f.tenant, "db", "", values, "file")
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, 3, v)
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db", nil, t).decode(t, &view)
	assert.Equal(t, "import:file", view.UpdatedBy)
	_, _, err = f.as.ImportSecret(f.tenant, "db", "", map[string]string{"BAD": "x"}, "file")
	assert.Error(t, err)

	// Revoking.
	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/secrets/db/grants/"+svc.PublicKey, nil, t)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &view)
	assert.Len(t, view.Grants, 1)

	// The audit: newest first, never a value; denied attempts included.
	r = f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db/audit?limit=100", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	var audit []AuditRecord
	r.decode(t, &audit)
	require.NotEmpty(t, audit)
	assert.Equal(t, SecretActionRevoke, audit[0].Action)
	actions := map[string]int{}
	transports := map[string]bool{}
	outcomes := map[string]bool{}
	for i, a := range audit {
		if a.Outcome == SecretOutcomeOK {
			actions[a.Action]++
		}
		transports[a.Transport] = true
		outcomes[a.Outcome] = true
		if i > 0 {
			assert.False(t, a.At.After(audit[i-1].At), "newest first")
		}
	}
	assert.GreaterOrEqual(t, actions[SecretActionRead], 3)
	assert.GreaterOrEqual(t, actions[SecretActionWrite], 3)
	assert.Equal(t, 2, actions[SecretActionGrant])
	assert.True(t, transports["nats"] && transports["https"] && transports["local"], transports)
	assert.True(t, outcomes[SecretOutcomeDenied] && outcomes[SecretOutcomeNotFound] && outcomes[SecretOutcomeOK])
	for _, a := range audit {
		if a.Identity == worker.PublicKey {
			assert.Equal(t, "worker", a.IdentityName)
		}
	}
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db/audit?limit=1", nil, t).decode(t, &audit)
	assert.Len(t, audit, 1)
	assert.Equal(t, http.StatusBadRequest, f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db/audit?limit=0", nil, t).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/audit", nil).status)

	// Deleting: versions and grants go, the audit stays.
	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/secrets/db", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `{"name":"db","deleted":true}`, string(r.body))
	assert.JSONEq(t, `{"name":"db","deleted":false}`, string(f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/secrets/db", nil, t).body))
	assert.Equal(t, notFound, f.do(t, workerBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil))
	assert.Empty(t, f.as.grantedSecrets(f.tenant, worker.PublicKey))
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/secrets/db/audit", nil, t).decode(t, &audit)
	assert.Equal(t, SecretActionRead, audit[0].Action)
	assert.Equal(t, SecretOutcomeNotFound, audit[0].Outcome)

	// Nothing stored, logged or listed carries a value in the clear.
	var versions []secretVersionRecord
	require.NoError(t, f.as.Store().ListScoped(f.tenant, secretVersionPrefix, &versions))
	for _, vr := range versions {
		assert.NotContains(t, vr.Sealed, vaultSecretValue)
	}
	f.noLeak(t, []string{vaultSecretValue}, r.body)
}

func TestRequestTransport(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	assert.Equal(t, "https", requestTransport(r))
	r.Header.Set(natsapi.HeaderTransport, natsapi.TransportNATS)
	assert.Equal(t, "https", requestTransport(r), "a header alone is not the bridge")
	r.RemoteAddr = "nats:ACCOUNT"
	assert.Equal(t, "nats", requestTransport(r))
}
