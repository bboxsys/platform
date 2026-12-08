package admin

import (
	"net/http"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRevocationOfAnExpiryLessJWTOutlivesThePrune: a JWT handed out before
// v0.39.0 (a stored token: no expiry) is ended on NATS only by its key's
// revocation, so that revocation is never dropped, while one of a key that
// held no stored token goes once it is older than the longest lifetime.
func TestRevocationOfAnExpiryLessJWTOutlivesThePrune(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHub(t, f.as)
	sysCreds, err := f.as.ServiceCredentials("SYS", "r1break")
	require.NoError(t, err)
	sysConn, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(sysCreds.JWT, sysCreds.Seed))
	require.NoError(t, err)
	t.Cleanup(sysConn.Close)

	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	gone, tok := f.agentToken(t, f.adminAccount, "pre-r1")
	// As a stored token of v0.38.0 was: no expiry, issued a month ago.
	old := resign(t, tok, kp, func(p map[string]any) {
		delete(p, "exp")
		p["iat"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
	})
	// The record as v0.38.0 left it, and the first start of v0.39.0.
	gone.Token = old
	require.NoError(t, f.as.Store().PutAgent(f.adminAccount, gone))
	f.as.clearStoredTokens()
	legacy, err := f.as.Store().LegacyJWTKeys(f.adminAccount)
	require.NoError(t, err)
	require.True(t, legacy[gone.PublicKey], "the key that held a stored token is recorded")

	connect := func() error {
		nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(old, gone.Seed), nats.MaxReconnects(0))
		if err == nil {
			nc.Close()
		}
		return err
	}
	require.NoError(t, connect(), "the old JWT works before the delete")

	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+gone.HostID, nil, t).status)
	require.NoError(t, pushAccountClaims(sysConn, f.as.Store(), f.adminAccount))
	require.Error(t, connect(), "refused right after the delete")

	// A day and an hour later: the stored entry is what it would be then
	// relative to now.
	account, err := f.as.Store().GetAccountByID(f.adminAccount)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	claims.Revocations[gone.PublicKey] = time.Now().Add(-25 * time.Hour).Unix()
	// A key that never held a stored token, revoked as long ago.
	fresh, err := nkeys.CreateUser()
	require.NoError(t, err)
	freshKey, err := fresh.PublicKey()
	require.NoError(t, err)
	claims.Revocations[freshKey] = time.Now().Add(-25 * time.Hour).Unix()
	require.NoError(t, f.as.signAccount(&account, claims))

	// Any later write to the account's revocations: another agent deleted.
	other, _ := f.agentToken(t, f.adminAccount, "another")
	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+other.HostID, nil, t).status)
	require.NoError(t, pushAccountClaims(sysConn, f.as.Store(), f.adminAccount))

	require.Error(t, connect(), "the deleted agent's JWT without an expiry is still refused on NATS")

	account, err = f.as.Store().GetAccountByID(f.adminAccount)
	require.NoError(t, err)
	claims, err = jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	require.Contains(t, claims.Revocations, gone.PublicKey)
	require.NotContains(t, claims.Revocations, freshKey, "an ordinary revocation older than the longest lifetime goes")
}

// TestLegacyJWTsAreRevokedAfterTheClearing (0018): the JWTs handed out
// before v0.39.0, stored tokens and credentials files with no expiry, stop
// connecting to NATS. A user's and a service's are revoked at the first
// start; an agent's once its paired JWT has had time to renew, so a paired
// agent is never cut off. JWTs minted from the clearing on connect.
func TestLegacyJWTsAreRevokedAfterTheClearing(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	kp, err := st.GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	legacy := func(b *user.UserBase) string {
		t.Helper()
		return resign(t, mintBearer(t, f.as, f.adminAccount, b), kp, func(p map[string]any) {
			delete(p, "exp")
			p["iat"] = time.Now().Add(-30 * 24 * time.Hour).Unix()
		})
	}

	svc, err := st.NewService(&user.UserConfig{AccountID: f.adminAccount, Name: "legacy_service"})
	require.NoError(t, err)
	svc.Token = legacy(&svc.UserBase)
	require.NoError(t, st.PutService(f.adminAccount, svc))
	u, err := st.NewUser(&user.UserConfig{Email: "legacy@example.com", Password: "pw", AccountID: f.adminAccount})
	require.NoError(t, err)
	u.Token = legacy(&u.UserBase)
	require.NoError(t, st.PutUser(f.adminAccount, u))
	agent, _ := f.agentToken(t, f.adminAccount, "legacy-agent")
	agent.Token = legacy(&agent.UserBase)
	require.NoError(t, st.PutAgent(f.adminAccount, agent))
	// The agent's paired session, issued by v0.38.0 an hour before the upgrade.
	paired := bearerIssuedAt(t, f.as, f.adminAccount, &agent.UserBase, time.Now().Add(-time.Hour))

	// The first start of v0.39.0.
	f.as.clearStoredTokens()
	hub := startOperatorHub(t, f.as)
	connect := func(token, seed string) error {
		nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(token, seed), nats.MaxReconnects(0))
		if err == nil {
			nc.Close()
		}
		return err
	}
	assert.Error(t, connect(svc.Token, svc.Seed), "a service's legacy JWT")
	assert.Error(t, connect(u.Token, u.Seed), "a user's legacy JWT")
	assert.NoError(t, connect(paired, agent.Seed), "a paired agent keeps its session")
	assert.NoError(t, connect(agent.Token, agent.Seed), "an agent's revocation waits")
	fresh, err := f.as.ServiceCredentials(f.adminAccount, "legacy_service")
	require.NoError(t, err)
	assert.NoError(t, connect(fresh.JWT, fresh.Seed), "a service's minted JWT")
	assert.NoError(t, connect(mintBearer(t, f.as, f.adminAccount, &u.UserBase), u.Seed), "a user's minted JWT")
	revs := accountRevocations(t, f.as, f.adminAccount)
	assert.Contains(t, revs, svc.PublicKey)
	assert.Contains(t, revs, u.PublicKey)
	assert.NotContains(t, revs, agent.PublicKey)

	// The delay has passed: as if the clearing were that long ago.
	set, err := st.legacyJWTKeySet(f.adminAccount)
	require.NoError(t, err)
	require.Equal(t, map[string]string{agent.PublicKey: IdentityKindAgent}, set.Pending)
	set.ClearedAt -= int64(legacyAgentRevocationDelay / time.Second)
	require.NoError(t, st.PutScoped(f.adminAccount, legacyJWTPrefix, "set", &set))
	f.as.revokeLegacyJWTs()
	sysCreds, err := f.as.ServiceCredentials("SYS", "r1legacy")
	require.NoError(t, err)
	sysConn, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(sysCreds.JWT, sysCreds.Seed))
	require.NoError(t, err)
	t.Cleanup(sysConn.Close)
	require.NoError(t, pushAccountClaims(sysConn, st, f.adminAccount))
	assert.Error(t, connect(agent.Token, agent.Seed), "an agent's legacy JWT")
	renewed := bearerIssuedAt(t, f.as, f.adminAccount, &agent.UserBase, time.Now().Add(-time.Hour))
	assert.NoError(t, connect(renewed, agent.Seed), "a JWT the agent renewed into after the clearing")

	set, err = st.legacyJWTKeySet(f.adminAccount)
	require.NoError(t, err)
	assert.Empty(t, set.Pending)
	keys, err := st.LegacyJWTKeys(f.adminAccount)
	require.NoError(t, err)
	assert.True(t, keys[svc.PublicKey] && keys[u.PublicKey] && keys[agent.PublicKey], "kept, so the prune never drops them")

	// A second start writes nothing more.
	n, err := st.ClearStoredTokens()
	require.NoError(t, err)
	assert.Equal(t, StoredTokenCounts{}, n)
}
