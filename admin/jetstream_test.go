package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stripJetStream signs an account again without JetStream limits, as the
// admin issued accounts before it gave them limits.
func stripJetStream(t *testing.T, adminServer *AdminServer, accountID string) {
	t.Helper()
	st := adminServer.Store()
	account, err := st.GetAccountByID(accountID)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	claims.Limits.JetStreamLimits = jwt.JetStreamLimits{}
	kp, err := st.GetOperatorKeyPair(adminServer.OperatorID())
	require.NoError(t, err)
	account.Token, err = claims.Encode(kp)
	require.NoError(t, err)
	account.Claims = claims
	require.NoError(t, st.PutAccount(account))
}

func accountClaims(t *testing.T, adminServer *AdminServer, accountID string) (*jwt.AccountClaims, string) {
	t.Helper()
	account, err := adminServer.Store().GetAccountByID(accountID)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	return claims, account.Token
}

// TestAccountsJetStream checks that new accounts carry JetStream limits and
// SYS does not, and that a start signs again, once, the accounts stored
// without them.
func TestAccountsJetStream(t *testing.T) {
	storeLocation := t.TempDir() + "/admin.db"
	adminServer := newTestAdminServer(t, storeLocation)
	adminAccountID := adminServer.AdminAccountID()
	operatorID := adminServer.OperatorID()
	sysAccountID, err := adminServer.GetSysAccountID()
	require.NoError(t, err)
	tenantID := makeAccount(t, adminServer, "tenant")

	for _, id := range []string{adminAccountID, tenantID} {
		claims, _ := accountClaims(t, adminServer, id)
		assert.True(t, claims.Limits.IsJSEnabled(), "a new account carries JetStream limits")
		assert.Equal(t, user.JetStreamLimits(), claims.Limits.JetStreamLimits)
	}
	sysClaims, sysToken := accountClaims(t, adminServer, sysAccountID)
	assert.False(t, sysClaims.Limits.IsJSEnabled(), "NATS refuses JetStream in the system account")
	assert.Empty(t, adminServer.claimUpdates, "nothing to migrate on first run")

	// Accounts as an earlier admin stored them.
	stripJetStream(t, adminServer, adminAccountID)
	stripJetStream(t, adminServer, tenantID)
	adminServer.Close()

	// The next start signs them again and remembers them for the push.
	adminServer = newTestAdminServer(t, storeLocation)
	assert.ElementsMatch(t, []string{adminAccountID, tenantID}, adminServer.claimUpdates)
	tokens := map[string]string{}
	for _, id := range []string{adminAccountID, tenantID} {
		claims, token := accountClaims(t, adminServer, id)
		assert.True(t, claims.Limits.IsJSEnabled())
		assert.Equal(t, user.JetStreamLimits(), claims.Limits.JetStreamLimits)
		assert.Equal(t, operatorID, claims.Issuer, "signed by the operator the controller trusts")
		vr := jwt.CreateValidationResults()
		claims.Validate(vr)
		assert.Empty(t, vr.Errors())
		stored, err := adminServer.Store().GetAccountByID(id)
		require.NoError(t, err)
		require.NotNil(t, stored.Claims)
		assert.True(t, stored.Claims.Limits.IsJSEnabled(), "the stored claims follow the token")
		tokens[id] = token
	}
	_, token := accountClaims(t, adminServer, sysAccountID)
	assert.Equal(t, sysToken, token, "SYS is never signed again")

	// The resolver route serves the new JWT.
	adminServer.AddHandlers()
	for id, want := range tokens {
		rr := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/jwt/v1/accounts/"+id, nil))
		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, want, rr.Body.String())
	}
	adminServer.Close()

	// A third start changes nothing.
	adminServer = newTestAdminServer(t, storeLocation)
	t.Cleanup(adminServer.Close)
	assert.Empty(t, adminServer.claimUpdates)
	for id, want := range tokens {
		_, token := accountClaims(t, adminServer, id)
		assert.Equal(t, want, token, "the migration is idempotent")
	}
}
