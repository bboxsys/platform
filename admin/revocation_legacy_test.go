package admin

import (
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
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
