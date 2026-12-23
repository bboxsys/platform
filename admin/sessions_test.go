package admin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mintBearer is a bearer of the identity for an hour, as the admin mints
// one.
func mintBearer(t *testing.T, as *AdminServer, account string, b *user.UserBase) string {
	t.Helper()
	kp, err := as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	tok, err := b.MintToken(kp, time.Hour)
	require.NoError(t, err)
	return tok
}

// bearerIssuedAt is mintBearer with the issue time iat in place of now.
func bearerIssuedAt(t *testing.T, as *AdminServer, account string, b *user.UserBase, iat time.Time) string {
	t.Helper()
	kp, err := as.Store().GetAccountKeyPair(account)
	require.NoError(t, err)
	return resign(t, mintBearer(t, as, account, b), kp, func(p map[string]any) { p["iat"] = iat.Unix() })
}

// resign changes a JWT's payload and signs it again with kp.
func resign(t *testing.T, token string, kp nkeys.KeyPair, change func(map[string]any)) string {
	t.Helper()
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var payload map[string]any
	require.NoError(t, dec.Decode(&payload))
	change(payload)
	raw, err = json.Marshal(payload)
	require.NoError(t, err)
	signing := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
	sig, err := kp.Sign([]byte(signing))
	require.NoError(t, err)
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// accountRevocations reads the account's JWT as the admin stores it.
func accountRevocations(t *testing.T, as *AdminServer, accountID string) jwt.RevocationList {
	t.Helper()
	account, err := as.Store().GetAccountByID(accountID)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	return claims.Revocations
}

// startOperatorHub runs a NATS server in operator mode with the admin as
// its account resolver.
func startOperatorHub(t *testing.T, as *AdminServer) *natsd.Server {
	t.Helper()
	return startOperatorHubWith(t, as, func(*natsd.Options) {})
}

// startOperatorHubWith is startOperatorHub with the options changed.
func startOperatorHubWith(t *testing.T, as *AdminServer, change func(*natsd.Options)) *natsd.Server {
	t.Helper()
	resolver := httptest.NewServer(as.Srv.Handler)
	t.Cleanup(resolver.Close)
	operatorJWT, err := as.GetOperatorJWT()
	require.NoError(t, err)
	op, err := jwt.DecodeOperatorClaims(operatorJWT)
	require.NoError(t, err)
	sys, err := as.GetSysAccountID()
	require.NoError(t, err)
	acc, err := natsd.NewURLAccResolver(resolver.URL + "/jwt/v1/accounts/")
	require.NoError(t, err)
	options := &natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: acc,
	}
	change(options)
	hub, err := natsd.NewServer(options)
	require.NoError(t, err)
	go hub.Start()
	require.True(t, hub.ReadyForConnections(5*time.Second))
	t.Cleanup(hub.Shutdown)
	return hub
}

// TestServiceCredentialsAreMinted: ServiceCredentials answers a JWT minted
// at the call that expires after ServiceJWTLifetime, says when, keeps the
// service's key, and stores no token.
func TestServiceCredentialsAreMinted(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	creds, err := as.ServiceCredentials("minted", "worker")
	require.NoError(t, err)
	claims, err := user.ValidateUserToken(creds.JWT, creds.AccountID)
	require.NoError(t, err)
	assert.InDelta(t, time.Now().Add(ServiceJWTLifetime).Unix(), claims.Expires, 5)
	assert.Equal(t, claims.Expires, creds.Expires.Unix())
	assert.Contains(t, creds.TrustedAccounts, as.AdminAccountID())

	again, err := as.ServiceCredentials("minted", "worker")
	require.NoError(t, err)
	claims2, err := jwt.DecodeUserClaims(again.JWT)
	require.NoError(t, err)
	assert.Equal(t, claims.Subject, claims2.Subject, "the service keeps its key")
	assert.Equal(t, creds.Seed, again.Seed)

	svc, err := as.Store().GetServiceByID(creds.AccountID, creds.AccountID+":worker")
	require.NoError(t, err)
	assert.Equal(t, claims.Subject, svc.PublicKey)
	assert.Empty(t, svc.Token, "no token is stored")
}

// TestStoredTokensClearedAtStart: the tokens earlier versions stored in
// users, agents and services are cleared at the admin's start, every
// record of every account; the step finds nothing the second time.
func TestStoredTokensClearedAtStart(t *testing.T) {
	dir := t.TempDir() + "/admin.db"
	as := newTestAdminServer(t, dir)
	tenant := makeAccount(t, as, "stored")
	st := as.Store()
	u, err := st.NewUser(&user.UserConfig{Email: "stored@example.com", AccountID: tenant})
	require.NoError(t, err)
	a, err := st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: "stored", Hostname: "stored.example.com"})
	require.NoError(t, err)
	svc, err := st.NewService(&user.UserConfig{AccountID: as.AdminAccountID(), Name: "stored"})
	require.NoError(t, err)
	// What an earlier version wrote: a JWT without an expiry.
	for _, b := range []*user.UserBase{&u.UserBase, &a.UserBase, &svc.UserBase} {
		kp, err := st.GetAccountKeyPair(b.AccountID)
		require.NoError(t, err)
		b.Token, err = jwt.NewUserClaims(b.PublicKey).Encode(kp)
		require.NoError(t, err)
	}
	require.NoError(t, st.PutUser(tenant, u))
	require.NoError(t, st.PutAgent(tenant, a))
	require.NoError(t, st.PutService(as.AdminAccountID(), svc))
	as.Close()

	as = newTestAdminServer(t, dir)
	t.Cleanup(as.Close)
	st = as.Store()
	accounts, err := st.GetAccounts()
	require.NoError(t, err)
	records := 0
	for _, acct := range *accounts {
		users, err := st.GetUsers(acct.ID)
		require.NoError(t, err)
		agents, err := st.GetAgents(acct.ID)
		require.NoError(t, err)
		services, err := st.GetServices(acct.ID)
		require.NoError(t, err)
		for _, x := range *users {
			records++
			assert.Empty(t, x.Token, x.ID)
		}
		for _, x := range *agents {
			records++
			assert.Empty(t, x.Token, x.ID)
		}
		for _, x := range *services {
			records++
			assert.Empty(t, x.Token, x.ID)
		}
	}
	assert.GreaterOrEqual(t, records, 4, "the default administrator and the three above")
	n, err := st.ClearStoredTokens()
	require.NoError(t, err)
	assert.Equal(t, StoredTokenCounts{}, n, "idempotent")
}

// TestClearStoredTokensCounts: one count per kind.
func TestClearStoredTokensCounts(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "counts")
	st := as.Store()
	for i, name := range []string{"a", "b"} {
		a, err := st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: name, Hostname: name + ".example.com"})
		require.NoError(t, err)
		a.Token = "stored"
		require.NoError(t, st.PutAgent(tenant, a))
		if i == 0 {
			u, err := st.NewUser(&user.UserConfig{Email: "counts@example.com", AccountID: tenant})
			require.NoError(t, err)
			u.Token = "stored"
			require.NoError(t, st.PutUser(tenant, u))
		}
	}
	svc, err := st.NewService(&user.UserConfig{AccountID: tenant, Name: "counts"})
	require.NoError(t, err)
	svc.Token = "stored"
	require.NoError(t, st.PutService(tenant, svc))
	logs := &logCapture{}
	as.Logger.AttachPublisher(logs, "admin_server", 0)
	as.clearStoredTokens()
	require.Eventually(t, func() bool { return strings.Contains(logs.all(), "stored identity tokens cleared") }, 5*time.Second, 10*time.Millisecond)
	line := logs.all()
	assert.Contains(t, line, `"users":1`)
	assert.Contains(t, line, `"agents":2`)
	assert.Contains(t, line, `"services":1`)
}

// TestDeletedIdentitiesAreRefused: after a delete,
// every token of the identity reads 401, writes included, and the
// identity's key is in its account's revocations.
func TestDeletedIdentitiesAreRefused(t *testing.T) {
	f := newVaultFixture(t)
	gone := makeTokenTestUser(t, f.as, f.tenant, "gone@tenant.example.com", []string{user.RoleAdministrator})
	goneSuper := makeTokenTestUser(t, f.as, f.adminAccount, "gone@admin.example.com", []string{user.RoleAdministrator})
	agent, agentBearer := f.agentToken(t, f.adminAccount, "gone-agent")
	svc, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.adminAccount, Name: "gone_service"})
	require.NoError(t, err)
	svcBearer := mintBearer(t, f.as, f.adminAccount, &svc.UserBase)

	reads := func(bearer, account string) []int {
		return []int{
			f.do(t, bearer, account, "GET", "/api/v1/roles", nil).status,
			f.do(t, bearer, account, "GET", "/api/v1/apitokens", nil).status,
			f.do(t, bearer, account, "POST", "/api/v1/apitokens", map[string]any{"name": "after", "token": "made-up"}).status,
			f.do(t, bearer, account, "GET", "/api/v1/users", nil).status,
		}
	}
	assert.Equal(t, http.StatusOK, f.do(t, gone.bearer, f.tenant, "GET", "/api/v1/roles", nil).status, "before the delete")
	assert.Equal(t, http.StatusOK, f.do(t, goneSuper.bearer, f.adminAccount, "GET", "/api/v1/accounts", nil).status)
	assert.Equal(t, http.StatusOK, f.do(t, agentBearer, f.adminAccount, "GET", "/api/v1/agents/me/secrets", nil).status)

	assert.Equal(t, http.StatusNoContent, f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/users/"+gone.user.ID, nil, t).status)
	assert.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/users/"+goneSuper.user.ID, nil, t).status)
	assert.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+agent.HostID, nil, t).status)
	assert.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/services/"+svc.ID, nil, t).status)

	unauthorized := []int{401, 401, 401, 401}
	assert.Equal(t, unauthorized, reads(gone.bearer, f.tenant), "a deleted tenant administrator")
	assert.Equal(t, unauthorized, reads(goneSuper.bearer, f.adminAccount), "a deleted user of the admin account")
	assert.Equal(t, http.StatusUnauthorized, f.do(t, goneSuper.bearer, f.adminAccount, "GET", "/api/v1/accounts", nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, goneSuper.bearer, f.adminAccount, "POST", "/api/v1/users", map[string]any{"email": "back@admin.example.com", "password": "a-password", "roles": []string{"administrator"}}).status)
	assert.Equal(t, unauthorized, reads(agentBearer, f.adminAccount), "a deleted agent")
	assert.Equal(t, http.StatusUnauthorized, f.do(t, agentBearer, f.adminAccount, "GET", "/api/v1/agents/me/secrets", nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, agentBearer, f.adminAccount, "GET", "/api/v1/accounts", nil).status)
	assert.Equal(t, unauthorized, reads(svcBearer, f.adminAccount), "a deleted service")

	tenantRev := accountRevocations(t, f.as, f.tenant)
	adminRev := accountRevocations(t, f.as, f.adminAccount)
	now := time.Now().Unix()
	for _, c := range []struct {
		rev jwt.RevocationList
		pk  string
	}{{tenantRev, gone.user.PublicKey}, {adminRev, goneSuper.user.PublicKey}, {adminRev, agent.PublicKey}, {adminRev, svc.PublicKey}} {
		at, ok := c.rev[c.pk]
		require.True(t, ok, c.pk)
		assert.InDelta(t, now, at, 5)
	}
	assert.Equal(t, http.StatusOK, f.as_(f.super, f.adminAccount, "GET", "/api/v1/accounts", nil, t).status, "the rest keep their sessions")
}

// TestRevokeSessions: POST users/me/revoke-sessions and users/{userID}/
// revoke-sessions end every token issued before the second of the call;
// one issued in it passes. The account's revocation is one second before.
func TestRevokeSessions(t *testing.T) {
	f := newVaultFixture(t)
	earlier := time.Now().Add(-10 * time.Second)
	old := bearerIssuedAt(t, f.as, f.tenant, &f.member.user.UserBase, earlier)
	require.Equal(t, http.StatusOK, f.do(t, old, f.tenant, "GET", "/api/v1/roles", nil).status)

	r := f.do(t, old, f.tenant, "POST", "/api/v1/users/me/revoke-sessions", nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var body struct {
		TokensValidAfter int64 `json:"tokens_valid_after"`
	}
	r.decode(t, &body)
	assert.InDelta(t, time.Now().Unix(), body.TokensValidAfter, 2)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, old, f.tenant, "GET", "/api/v1/roles", nil).status, "issued before")
	same := bearerIssuedAt(t, f.as, f.tenant, &f.member.user.UserBase, time.Unix(body.TokensValidAfter, 0))
	assert.Equal(t, http.StatusOK, f.do(t, same, f.tenant, "GET", "/api/v1/roles", nil).status, "issued in the same second")
	stored, err := f.as.Store().GetUserByID(f.tenant, f.member.user.ID)
	require.NoError(t, err)
	assert.Equal(t, body.TokensValidAfter, stored.TokensValidAfter)
	assert.Equal(t, body.TokensValidAfter-1, accountRevocations(t, f.as, f.tenant)[f.member.user.PublicKey])

	// An administrator ends another user's sessions.
	target := makeTokenTestUser(t, f.as, f.tenant, "target@tenant.example.com", []string{user.RoleUser})
	targetOld := bearerIssuedAt(t, f.as, f.tenant, &target.user.UserBase, earlier)
	path := "/api/v1/users/" + target.user.ID + "/revoke-sessions"
	assert.Equal(t, http.StatusForbidden, f.do(t, same, f.tenant, "POST", path, nil).status, "a member")
	assert.Equal(t, http.StatusNotFound, f.as_(f.otherAdmin, f.other, "POST", path, nil, t).status, "another account's administrator")
	assert.Equal(t, http.StatusOK, f.do(t, targetOld, f.tenant, "GET", "/api/v1/roles", nil).status)
	r = f.as_(f.tenantAdmin, f.tenant, "POST", path, nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, targetOld, f.tenant, "GET", "/api/v1/roles", nil).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/users/"+f.tenant+":nobody@tenant.example.com/revoke-sessions", nil, t).status)
	r = f.as_(f.super, f.adminAccount, "POST", path+"?account_id="+f.tenant, nil, t)
	assert.Equal(t, http.StatusOK, r.status, string(r.body))

	// Agents and services have no sessions to end here.
	_, agentBearer := f.agentToken(t, f.tenant, "revoker")
	assert.Equal(t, http.StatusForbidden, f.do(t, agentBearer, f.tenant, "POST", "/api/v1/users/me/revoke-sessions", nil).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, agentBearer, f.tenant, "POST", path, nil).status)
}

// TestPasswordChangeEndsSessions: a changed password ends every session of
// the user, the caller's included.
func TestPasswordChangeEndsSessions(t *testing.T) {
	f := newVaultFixture(t)
	old := bearerIssuedAt(t, f.as, f.tenant, &f.member.user.UserBase, time.Now().Add(-10*time.Second))
	other := bearerIssuedAt(t, f.as, f.tenant, &f.member.user.UserBase, time.Now().Add(-5*time.Second))
	r := f.do(t, old, f.tenant, "PUT", "/api/v1/users/me/password", map[string]string{"current_password": "pw", "new_password": "a-new-password"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, old, f.tenant, "GET", "/api/v1/roles", nil).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, other, f.tenant, "GET", "/api/v1/roles", nil).status)
}

// TestPasswordChangeCountsTowardTheLock: the current password of a change
// is checked as a sign-in checks it. Wrong ones count toward the user's
// lock; while it holds, the change answers 403 with Retry-After before the
// password is checked, the right one included; once it has passed the
// change goes through.
func TestPasswordChangeCountsTowardTheLock(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	bearer := bearerIssuedAt(t, f.as, f.tenant, &f.member.user.UserBase, time.Now())
	change := func(current string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(map[string]string{"current_password": current, "new_password": "a-new-password"})
		require.NoError(t, err)
		r := httptest.NewRequest("PUT", "/api/v1/users/me/password", bytes.NewReader(raw))
		r.Header.Set("X-Blackbox-AccountID", f.tenant)
		r.Header.Set("Authorization", "Bearer "+bearer)
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	for i := 0; i < client.LoginFailureLimit; i++ {
		r := change("wrong-password")
		require.Equal(t, http.StatusUnauthorized, r.Code, "try %d: %s", i+1, r.Body.String())
	}
	a, err := st.GetActivity(f.tenant, f.member.user.ID)
	require.NoError(t, err)
	require.True(t, a.Locked, "the failed changes set the sign-in lock")

	r := change("pw")
	require.Equal(t, http.StatusForbidden, r.Code, r.Body.String())
	assert.JSONEq(t, `{"error":"account locked"}`, r.Body.String())
	assert.NotEmpty(t, r.Header().Get("Retry-After"))
	valid, err := st.ValidateUserPassword(f.tenant, f.member.user.ID, "pw")
	require.NoError(t, err)
	assert.True(t, valid, "no change while locked")

	// The lock's time passes.
	a.LockedAt = a.LockedAt.Add(-client.LoginLockDuration - time.Minute)
	require.NoError(t, st.PutActivity(f.tenant, a))
	r = change("pw")
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
	a, err = st.GetActivity(f.tenant, f.member.user.ID)
	require.NoError(t, err)
	assert.False(t, a.Locked)
	assert.Zero(t, a.FailedLoginCount, "a right password clears the count")
}

// TestRevocationsArePruned: a write drops the entries older than the
// longest JWT lifetime the account issues and keeps the rest, "*"
// included.
func TestRevocationsArePruned(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "pruned")
	account, err := as.Store().GetAccountByID(tenant)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	now := time.Now()
	longest := as.longestJWTLifetime(tenant)
	assert.Equal(t, ServiceJWTLifetime, longest, "60 minute sessions: the services' 24 h is the longest")
	claims.RevokeAt("UOLD", now.Add(-longest-time.Hour))
	claims.RevokeAt("UKEPT", now.Add(-longest+time.Hour))
	claims.RevokeAt(jwt.All, now.Add(-400*24*time.Hour))
	require.NoError(t, as.signAccount(&account, claims))

	require.NoError(t, as.revokeIdentity(tenant, "UNEW", now))
	rev := accountRevocations(t, as, tenant)
	assert.NotContains(t, rev, "UOLD")
	assert.Contains(t, rev, "UKEPT")
	assert.Contains(t, rev, jwt.All)
	assert.Equal(t, now.Unix(), rev["UNEW"])
}

// TestAgentConfigurationAnswersAMintedJWT: registration answers a JWT that
// expires, never a stored one.
func TestAgentConfigurationAnswersAMintedJWT(t *testing.T) {
	f := newVaultFixture(t)
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/agents/configuration", map[string]any{"account_id": f.tenant, "host_id": "registered", "hostname": "registered.example.com"}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ac user.AgentConfiguration
	r.decode(t, &ac)
	claims, err := user.ValidateUserToken(ac.JWT, f.tenant)
	require.NoError(t, err)
	assert.InDelta(t, time.Now().Add(HostJWTLifetime).Unix(), claims.Expires, 5)
	assert.Equal(t, claims.Expires, ac.JWTExpiresAt.Unix())
	agent, err := f.as.Store().GetAgentByHostID(f.tenant, "registered")
	require.NoError(t, err)
	assert.Equal(t, agent.PublicKey, claims.Subject)
	assert.Empty(t, agent.Token)
}

// TestDeletedAgentIsDisconnectedOnNATS: deleting an agent writes its key
// into the account's revocations; once the account JWT reaches the server
// the agent's connection is closed and the JWT is refused, while another
// agent stays connected.
func TestDeletedAgentIsDisconnectedOnNATS(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHub(t, f.as)
	sysCreds, err := f.as.ServiceCredentials("SYS", "revocation_test")
	require.NoError(t, err)
	sysConn, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(sysCreds.JWT, sysCreds.Seed))
	require.NoError(t, err)
	t.Cleanup(sysConn.Close)

	connect := func(a *user.Agent) (*nats.Conn, chan struct{}, string) {
		tok := f.bearerFor(t, f.adminAccount, a)
		closed := make(chan struct{})
		nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(tok, a.Seed), nats.MaxReconnects(0),
			nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc, closed, tok
	}
	gone, _ := f.agentToken(t, f.adminAccount, "gone-nats")
	kept, _ := f.agentToken(t, f.adminAccount, "kept-nats")
	goneConn, goneClosed, goneJWT := connect(gone)
	keptConn, _, _ := connect(kept)
	require.True(t, goneConn.IsConnected())

	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+gone.HostID, nil, t).status)
	require.NoError(t, pushAccountClaims(sysConn, f.as.Store(), f.adminAccount))
	select {
	case <-goneClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("the deleted agent's connection is still open")
	}
	_, err = nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(goneJWT, gone.Seed), nats.MaxReconnects(0))
	assert.Error(t, err, "its JWT is refused")
	assert.True(t, keptConn.IsConnected(), "another agent stays")
}

// TestSessionSubjectsBoundToTheKeyOnNATS: an identity whose JWT restricts
// publishing publishes logs and usage under its own key alone.
func TestSessionSubjectsBoundToTheKeyOnNATS(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHub(t, f.as)
	a, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.tenant, HostID: "bound", Hostname: "bound.example.com",
		Permissions: &user.NATSPermissions{PublishAllow: []string{"sys.log.>", "sys.ai.>", "api.example_service.>"}}})
	require.NoError(t, err)
	tok, _, err := f.as.issueAgentJWT(f.tenant, a)
	require.NoError(t, err)
	violations := make(chan string, 8)
	nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(tok, a.Seed),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { violations <- err.Error() }))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	publish := func(subject string) string {
		t.Helper()
		require.NoError(t, nc.Publish(subject, nil))
		require.NoError(t, nc.Flush())
		select {
		case v := <-violations:
			return v
		case <-time.After(300 * time.Millisecond):
			return ""
		}
	}
	for _, s := range []string{"sys.log.agent." + a.PublicKey, "sys.ai.usage.model." + a.PublicKey, "sys.ai.heartbeat.model." + a.PublicKey} {
		assert.Empty(t, publish(s), s)
	}
	// An agent logs under its own name alone, never a service's.
	for _, s := range []string{"sys.log.agent", "sys.log.files." + a.PublicKey, "sys.log.admin_server", "sys.log.gateway.UOTHERKEY", "sys.ai.usage.gateway", "sys.ai.usage.gateway.UOTHERKEY"} {
		assert.Contains(t, strings.ToLower(publish(s)), "permissions violation", s)
	}
}

// TestServiceSessionRenews: a session renews at half its credentials'
// lifetime, retries a failed renewal, moves every attached client onto the
// new JWT (the server would close one past the old JWT's expiry), answers
// the new JWT, and logs one line per renewal without the JWT or the seed.
func TestServiceSessionRenews(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.AddHandlers()
	hub := startOperatorHub(t, as)
	logs := &logCapture{}
	as.Logger.AttachPublisher(logs, "admin_server", 0)

	creds, err := as.ServiceCredentials("renewed", "worker")
	require.NoError(t, err)
	svc, err := as.Store().GetServiceByID(creds.AccountID, creds.AccountID+":worker")
	require.NoError(t, err)
	kp, err := as.Store().GetAccountKeyPair(creds.AccountID)
	require.NoError(t, err)
	var fail atomic.Int32
	fail.Store(-1)
	var mints atomic.Int32
	// Credentials that live three seconds, so a renewal comes within two.
	short := func() (*user.Credentials, error) {
		n := mints.Add(1)
		if n == fail.Load() {
			return nil, errors.New("made-up failure")
		}
		exp := time.Now().Add(3 * time.Second).Truncate(time.Second).Add(time.Second)
		tok, err := svc.IssueToken(kp, svc.Permissions, exp)
		if err != nil {
			return nil, err
		}
		c := *creds
		c.JWT, c.Expires = tok, exp
		return &c, nil
	}
	fail.Store(2) // the first renewal fails and is tried again
	s, err := as.newServiceSession("renewed", "worker", short)
	require.NoError(t, err)
	s.setRetry(200 * time.Millisecond)
	t.Cleanup(s.Close)
	first, err := s.Token()
	require.NoError(t, err)

	var client atomic.Pointer[messenger.Client]
	nc, err := nats.Connect(hub.ClientURL(),
		nats.UserJWT(func() (string, error) {
			if mc := client.Load(); mc != nil {
				return mc.JWT(), nil
			}
			return first, nil
		}, func(nonce []byte) ([]byte, error) {
			ukp, err := nkeys.FromSeed([]byte(svc.Seed))
			if err != nil {
				return nil, err
			}
			return ukp.Sign(nonce)
		}),
		nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
	require.NoError(t, err)
	mc, err := messenger.NewClientFromConn(nc, "unit_testing", "session")
	require.NoError(t, err)
	mc.SetJWT(first)
	client.Store(mc)
	t.Cleanup(nc.Close)
	s.Attach(mc)

	require.Eventually(t, func() bool { return mints.Load() >= 3 }, 6*time.Second, 50*time.Millisecond, "renewed after a failure")
	// The count rises when a mint starts; the session holds the new token
	// only once that mint has returned.
	var renewed string
	require.Eventually(t, func() bool {
		tok, err := s.Token()
		renewed = tok
		return err == nil && tok != first
	}, time.Second, 10*time.Millisecond, "the session holds the renewed token")
	assert.Equal(t, renewed, s.Credentials().JWT)
	require.Eventually(t, func() bool { return mc.JWT() != first }, time.Second, 20*time.Millisecond, "the client has the new JWT")
	assert.Equal(t, s.Credentials().JWT, mc.JWT())

	// Past the first JWT's expiry the client is still connected, on a
	// later JWT.
	firstClaims, err := jwt.DecodeUserClaims(first)
	require.NoError(t, err)
	time.Sleep(time.Until(time.Unix(firstClaims.Expires, 0).Add(500 * time.Millisecond)))
	require.Eventually(t, nc.IsConnected, 3*time.Second, 20*time.Millisecond)
	assert.GreaterOrEqual(t, nc.Stats().Reconnects, uint64(1))

	require.Eventually(t, func() bool {
		all := logs.all()
		return strings.Contains(all, `"outcome":"renewed"`) && strings.Contains(all, `"outcome":"failed"`)
	}, 5*time.Second, 20*time.Millisecond)
	all := logs.all()
	assert.Contains(t, all, `"service":"worker"`)
	assert.NotContains(t, all, first)
	assert.NotContains(t, all, renewed)
	assert.NotContains(t, all, svc.Seed)

	s.Close()
	s.Close()
}

// TestNewServiceSession: the public constructor mints through
// ServiceCredentials, with a renewal at half of ServiceJWTLifetime.
func TestNewServiceSession(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	s, err := as.NewServiceSession("sessions", "worker")
	require.NoError(t, err)
	t.Cleanup(s.Close)
	c := s.Credentials()
	claims, err := user.ValidateUserToken(c.JWT, c.AccountID)
	require.NoError(t, err)
	assert.InDelta(t, time.Now().Add(ServiceJWTLifetime).Unix(), claims.Expires, 5)
	assert.InDelta(t, time.Now().Add(ServiceJWTLifetime/2).Unix(), renewAt(c).Unix(), 5)
	tok, err := s.Token()
	require.NoError(t, err)
	assert.Equal(t, c.JWT, tok)
}

// TestLogoutAnswers: GET /api/v1/logout with the password marks the user
// signed out (no 500); with a bearer it answers 401, as before.
func TestLogoutAnswers(t *testing.T) {
	f := newVaultFixture(t)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/logout", nil)
	r.SetBasicAuth("member@tenant.example.com", "pw")
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.NotContains(t, rr.Body.String(), `"token"`)
	assert.Equal(t, http.StatusUnauthorized, f.as_(f.member, f.tenant, "GET", "/api/v1/logout", nil, t).status)
}

// TestRevokeSessionsNeverTools: the revoke-sessions routes are never the
// assistant's tools (aiDeniedRoutes; the document tags them Auth).
func TestRevokeSessionsNeverTools(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	for _, p := range []string{"/api/v1/users/me/revoke-sessions", "/api/v1/users/a:b@example.com/revoke-sessions", "/api/v1/users/{userID}/revoke-sessions"} {
		assert.False(t, include("POST", p), p)
	}
	assert.True(t, include("GET", "/api/v1/users/a:b@example.com"), "the neighbour stays a tool")
}

// TestNewServiceSessionByID: a by-ID session renews at half of a
// lifetime SetLifetimesForTest shortened, never makes an account, and
// after its account is deleted renews nothing and brings nothing back.
func TestNewServiceSessionByID(t *testing.T) {
	t.Cleanup(SetLifetimesForTest(4*time.Second, 6*time.Second))
	f := newVaultFixture(t)
	assert.Equal(t, 6*time.Second, agentLifetime(AgentKindHost), "a host agent's JWT")
	assert.Equal(t, KubernetesJWTLifetime, agentLifetime(AgentKindKubernetes))

	_, err := f.as.NewServiceSessionByID("ANOSUCHACCOUNT", "worker")
	require.ErrorIs(t, err, errNoSuchAccount)
	services, err := f.as.Store().GetServices("ANOSUCHACCOUNT")
	assert.True(t, err != nil || services == nil || len(*services) == 0, "no service record for an account that does not exist")

	s, err := f.as.NewServiceSessionByID(f.other, "worker")
	require.NoError(t, err)
	t.Cleanup(s.Close)
	first := s.Credentials()
	assert.Equal(t, f.other, first.AccountID)
	assert.Empty(t, first.TrustedAccounts)
	claims, err := user.ValidateUserToken(first.JWT, f.other)
	require.NoError(t, err)
	assert.InDelta(t, time.Now().Add(4*time.Second).Unix(), claims.Expires, 1)
	require.Eventually(t, func() bool { return s.Credentials().JWT != first.JWT }, 10*time.Second, 50*time.Millisecond, "renewed at half of the lifetime")

	// The account goes: the renewals fail and make nothing.
	s.setRetry(50 * time.Millisecond)
	r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+f.other, nil, t)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	time.Sleep(3 * time.Second)
	_, err = f.as.Store().GetAccountByID(f.other)
	assert.Error(t, err, "the account stays deleted")
	byName, err := f.as.Store().GetAccountByName("other")
	assert.True(t, err != nil || byName.ID == "", "and is not made again by name")
	services, err = f.as.Store().GetServices(f.other)
	assert.True(t, err != nil || services == nil || len(*services) == 0, "no service record is written for it")
	_, err = f.as.NewServiceSessionByID(f.other, "worker")
	assert.ErrorIs(t, err, errNoSuchAccount)
}
