package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteAccountLeavesNothing (issue 0097): a deleted account's tokens
// are refused at once, nothing of it is left in the store (its records,
// its users' e-mail and OAuth index entries, its invitations' index), its
// users' addresses are free again, and every JWT it signed is revoked on
// NATS.
func TestDeleteAccountLeavesNothing(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": vaultSecretValue}}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NoError(t, st.PutAPIToken(f.tenant, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "made-up-api-key"}))
	require.NoError(t, st.PutOAuthIdentity(f.tenant, &user.OAuthIdentity{Provider: "google", Subject: "made-up-subject", UserID: f.member.user.ID}))
	require.NoError(t, st.PutInvitation(&user.Invitation{ID: "inv-1", Token: "made-up-invitation", AccountID: f.tenant, Email: "new@tenant.example.com", ExpiresAt: time.Now().Add(time.Hour)}))
	_, agentBearer := f.agentToken(t, f.tenant, "worker")
	require.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/users", nil, t).status)
	require.True(t, f.as.auth.IsPublicKeyTrusted(f.tenant))

	// Another tenant's administrator may not delete it.
	require.Equal(t, http.StatusForbidden, f.as_(f.otherAdmin, f.other, "DELETE", "/api/v1/accounts/"+f.tenant, nil, t).status)

	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+f.tenant, nil, t)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))

	// Its tokens are refused at once, on every route.
	assert.False(t, f.as.auth.IsPublicKeyTrusted(f.tenant))
	for _, p := range []string{"/api/v1/users", "/api/v1/secrets", "/api/v1/roles", "/api/v1/users/me"} {
		assert.Equal(t, http.StatusUnauthorized, f.as_(f.tenantAdmin, f.tenant, "GET", p, nil, t).status, p)
		assert.Equal(t, http.StatusUnauthorized, f.as_(f.member, f.tenant, "GET", p, nil, t).status, p)
	}
	assert.Equal(t, http.StatusUnauthorized, f.do(t, agentBearer, f.tenant, "GET", "/api/v1/secrets/db/value", nil).status)

	// Nothing of it is left: no record scoped to it, no index entry that
	// names it, no account record.
	var left []string
	require.NoError(t, st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			if strings.HasPrefix(key, f.tenant+":") || key == accountKeyPrefix+f.tenant {
				left = append(left, key)
				return nil
			}
			var idx struct {
				AccountID string `json:"account_id"`
			}
			if json.Unmarshal(value, &idx) == nil && idx.AccountID == f.tenant {
				left = append(left, key)
			}
			return nil
		})
	}))
	assert.Empty(t, left)

	// Its users' addresses are free for another account.
	_, err := st.NewUser(&user.UserConfig{AccountID: f.other, Email: "admin@tenant.example.com", Password: "made-up-password"})
	require.NoError(t, err)

	// The other accounts are as they were.
	assert.Equal(t, http.StatusOK, f.as_(f.otherAdmin, f.other, "GET", "/api/v1/users", nil, t).status)

	// Every JWT the account signed is revoked: with no NATS connection the
	// push is queued, and its JWT is kept for the queue.
	f.as.claimUpdatesMu.Lock()
	token, queued := f.as.deletedClaims[f.tenant]
	f.as.claimUpdatesMu.Unlock()
	require.True(t, queued)
	claims, err := jwt.DecodeAccountClaims(token)
	require.NoError(t, err)
	at, ok := claims.Revocations[jwt.All]
	require.True(t, ok)
	assert.WithinDuration(t, time.Now(), time.Unix(at, 0), time.Minute)

	f.noLeak(t, []string{vaultSecretValue, "made-up-api-key"})
}

// TestDeleteAccountDataLeavesOtherAccounts: the data of one account goes,
// the same kinds of another stay, and an index entry that names another
// account is kept even under the same address.
func TestDeleteAccountDataLeavesOtherAccounts(t *testing.T) {
	st := newTestStore(t)
	operator, one := bootstrapAccount(t, st, "one")
	two, err := st.NewAccount(user.AccountConfig{Name: "two", OperatorID: operator.ID})
	require.NoError(t, err)
	for _, a := range []string{one.ID, two.ID} {
		u, err := st.NewUser(&user.UserConfig{AccountID: a, Email: a[:8] + "@example.com", Password: "made-up-password"})
		require.NoError(t, err)
		require.NoError(t, st.PutOAuthIdentity(a, &user.OAuthIdentity{Provider: "google", Subject: "sub-" + a[:8], UserID: u.ID}))
	}
	require.NoError(t, st.DeleteAccountData(one.ID))

	users, err := st.GetUsers(one.ID)
	require.NoError(t, err)
	assert.Empty(t, *users)
	_, _, err = st.GetUserByEmail(one.ID[:8] + "@example.com")
	assert.Error(t, err)
	_, _, err = st.GetOAuthIdentityBySubject("google", "sub-"+one.ID[:8])
	assert.Error(t, err)

	users, err = st.GetUsers(two.ID)
	require.NoError(t, err)
	assert.Len(t, *users, 1)
	_, _, err = st.GetUserByEmail(two.ID[:8] + "@example.com")
	assert.NoError(t, err)
	_, _, err = st.GetOAuthIdentityBySubject("google", "sub-"+two.ID[:8])
	assert.NoError(t, err)
	_, err = st.GetAccountByID(one.ID)
	assert.NoError(t, err, "the record is DeleteAccount's")

	assert.ErrorIs(t, st.DeleteAccountData(""), errInvalidScope)
	assert.ErrorIs(t, st.DeleteAccountData("A:B"), errInvalidScope)
}

// TestDeleteAccountOfNoAccount: an account's data is everything under its
// ID, so an ID that names no account answers 404 and deletes nothing, the
// IDs that are prefixes of unscoped records included.
func TestDeleteAccountOfNoAccount(t *testing.T) {
	for _, id := range []string{"account", "operator", "user_email_index"} {
		t.Run(id, func(t *testing.T) {
			f := newVaultFixture(t)
			st := f.as.Store()
			before, err := st.GetAccounts()
			require.NoError(t, err)
			operators, err := st.GetOperators()
			require.NoError(t, err)
			_, _, err = st.GetUserByEmail(f.tenantAdmin.user.Email)
			require.NoError(t, err)

			r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+id, nil, t)
			assert.Equal(t, http.StatusNotFound, r.status, "deleting %q, which is no account", id)

			after, err := st.GetAccounts()
			require.NoError(t, err)
			assert.Len(t, *after, len(*before), "account records were deleted")
			_, err = st.GetAccountByID(f.adminAccount)
			assert.NoError(t, err, "the admin account's record is gone")
			ops, err := st.GetOperators()
			require.NoError(t, err)
			assert.Len(t, *ops, len(*operators), "operator records were deleted")
			_, _, err = st.GetUserByEmail(f.tenantAdmin.user.Email)
			assert.NoError(t, err, "the e-mail index of another account was deleted")
		})
	}
}
