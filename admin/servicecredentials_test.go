package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheServiceCredentialsRouteMakesNoAccount: the route answers a super
// administrator the credentials of a service of an account on record, and
// 404 for any other name, with nothing made. A super administrator's API
// key is refused. ServiceCredentials in process still makes the account.
func TestTheServiceCredentialsRouteMakesNoAccount(t *testing.T) {
	f := newKeyFixture(t)
	adminAccount := f.as.AdminAccountID()
	root := makeTokenTestUser(t, f.as, adminAccount, "second-root@example.com", []string{user.RoleAdministrator})
	accounts := func() int {
		all, err := f.as.Store().GetAccounts()
		require.NoError(t, err)
		return len(*all)
	}
	before := accounts()

	rr := f.do(root.bearer, adminAccount, http.MethodGet, "/api/v1/servicecredentials/no-such-account/worker", "")
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.JSONEq(t, `{"error":"account not found"}`, rr.Body.String())
	assert.Equal(t, before, accounts())

	const path = "/api/v1/servicecredentials/tenant-keys/worker"
	rr = f.do(root.bearer, adminAccount, http.MethodGet, path, "")
	require.Equal(t, http.StatusOK, rr.Code)
	var got user.Credentials
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	want, err := f.as.ServiceCredentials("tenant-keys", "worker")
	require.NoError(t, err)
	assert.Equal(t, f.tenant, got.AccountID)
	assert.NotEmpty(t, got.JWT)
	assert.NotZero(t, got.Expires)
	assert.True(t, want.Seed == got.Seed, "the same service identity")
	assert.ElementsMatch(t, want.TrustedAccounts, got.TrustedAccounts)
	assert.Equal(t, before, accounts())

	// No API key, a super administrator's included, and no other user.
	key := f.makeSuperKey(t, root.user)
	for name, c := range map[string]struct{ bearer, account string }{
		"a super administrator's key":      {key, ""},
		"an account administrator's token": {f.admin.bearer, f.tenant},
		"a user's token":                   {f.member.bearer, f.tenant},
	} {
		for _, p := range []string{path, "/api/v1/servicecredentials/no-such-account/worker"} {
			assert.Equal(t, http.StatusForbidden, f.do(c.bearer, c.account, http.MethodGet, p, "").Code, name)
		}
	}
	assert.Equal(t, before, accounts())

	_, err = f.as.ServiceCredentials("made-in-process", "worker")
	require.NoError(t, err)
	assert.Equal(t, before+1, accounts())
}
