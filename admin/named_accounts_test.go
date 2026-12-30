package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namesake stores another account of the name of an account, as versions
// before v0.69.0 let one be made: later, and before it in the store's order,
// which was the order they looked in.
func namesake(t *testing.T, as *AdminServer, of string) string {
	t.Helper()
	first, err := as.st.GetAccountByID(of)
	require.NoError(t, err)
	kp, err := as.st.GetOperatorKeyPair(as.OperatorID())
	require.NoError(t, err)
	for range 100_000 {
		a, err := user.NewAccount(user.AccountConfig{Name: first.Name, OperatorID: as.OperatorID()}, kp)
		require.NoError(t, err)
		if a.ID < of {
			require.True(t, a.CreatedAt.After(first.CreatedAt))
			require.NoError(t, as.st.PutAccount(a))
			return a.ID
		}
	}
	t.Skip("the account's id is the lowest there is")
	return ""
}

func systemAccount(t *testing.T, as *AdminServer) string {
	t.Helper()
	id, err := as.GetSysAccountID()
	require.NoError(t, err)
	require.NotEmpty(t, id)
	return id
}

// The accounts the platform and its host find by a name stay the ones they
// were, whatever other accounts have the name, over a restart too.
func TestAnAccountFoundByItsNameStaysTheOneItWas(t *testing.T) {
	dir := t.TempDir() + "/admin.db"
	as := newTestAdminServer(t, dir)
	require.NoError(t, as.EnableNodes())
	named := func(name string) string {
		t.Helper()
		creds, err := as.ServiceCredentials(name, "worker")
		require.NoError(t, err)
		return creds.AccountID
	}
	want := map[string]string{systemAccountName: systemAccount(t, as), NodesAccountName: as.NodesAccountID(),
		"ADMIN": as.AdminAccountID(), FleetAccountName: named(FleetAccountName), "work": named("work")}
	host, err := as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	want["records"] = host
	check := func() {
		t.Helper()
		got := map[string]string{systemAccountName: systemAccount(t, as), "ADMIN": named("ADMIN"),
			FleetAccountName: named(FleetAccountName), "work": named("work")}
		require.NoError(t, as.EnableNodes())
		got[NodesAccountName] = as.NodesAccountID()
		got["records"], err = as.EnsureHostAccount("records", "")
		require.NoError(t, err)
		assert.Equal(t, want, got)
		for name, id := range want {
			a, err := as.st.GetAccountByName(name)
			require.NoError(t, err)
			assert.Equal(t, id, a.ID, name)
		}
		assert.Equal(t, "system", as.platformAccount(want[systemAccountName]))
	}
	for name, id := range want {
		other := namesake(t, as, id)
		assert.Empty(t, as.platformAccount(other), "%s: another of the name can be deleted", name)
	}
	check()
	as.Close()
	as = newTestAdminServer(t, dir)
	defer func() { as.Close() }()
	check()

	// One that is deleted leaves its name to be made again.
	for {
		a, err := as.st.GetAccountByName("work")
		require.NoError(t, err)
		if a.ID == "" {
			break
		}
		require.NoError(t, as.st.DeleteAccount(a.ID))
	}
	assert.NotEqual(t, want["work"], named("work"))
}

// A store of an earlier version with two accounts named SYS starts on the one
// that was made first, says so by the name alone, and takes from it the
// JetStream limits it was given while the other had its place.
func TestAStartWithTwoSystemAccountsTakesTheFirst(t *testing.T) {
	f := newVaultFixture(t)
	as := f.as
	first := systemAccount(t, as)
	other := namesake(t, as, first)
	// As a start of that version left the two.
	require.NoError(t, as.st.DeleteOneByKey(namedAccountPrefix+systemAccountName))
	kp, err := as.st.GetOperatorKeyPair(as.OperatorID())
	require.NoError(t, err)
	a, err := as.st.GetAccountByID(first)
	require.NoError(t, err)
	_, err = a.EnableJetStream(kp)
	require.NoError(t, err)
	require.NoError(t, as.st.PutAccount(a))
	as.namesakesTold.Clear()

	as.settleSystemAccount()
	as.migrateAccountsJetStream()
	assert.Equal(t, first, systemAccount(t, as))
	claims, _ := accountClaims(t, as, first)
	assert.False(t, claims.Limits.IsJSEnabled(), "NATS refuses JetStream in the system account")
	claims, _ = accountClaims(t, as, other)
	assert.True(t, claims.Limits.IsJSEnabled(), "the other is an account as any")
	const line = "accounts: more than one account has this name"
	require.Eventually(t, func() bool { return strings.Contains(f.logs.all(), line) }, 5*time.Second, 5*time.Millisecond)
	for _, l := range strings.Split(f.logs.all(), "\n") {
		if strings.Contains(l, line) {
			assert.NotContains(t, l, first)
			assert.NotContains(t, l, other)
		}
	}

	// The platform's is not deleted; the other is, and nothing is lost by it.
	assert.Equal(t, http.StatusConflict, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+first, nil, t).status)
	assert.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+other, nil, t).status)
	assert.Equal(t, first, systemAccount(t, as))
}

// A hub of an earlier version with two accounts named nodes goes on with the
// one its nodes are paired in, and without nodes with the first.
func TestAHubWithTwoNodesAccountsKeepsItsNodes(t *testing.T) {
	for _, paired := range []bool{false, true} {
		dir := t.TempDir() + "/admin.db"
		as := newTestAdminServer(t, dir)
		require.NoError(t, as.EnableNodes())
		first := as.NodesAccountID()
		other := namesake(t, as, first)
		require.NoError(t, as.st.DeleteOneByKey(namedAccountPrefix+NodesAccountName))
		require.NoError(t, as.st.PutOne(nodesHubKey, nodesHubRecord{AccountID: other}))
		want := first
		if paired {
			want = other
			require.NoError(t, as.st.PutScoped(other, nodeRecordPrefix, "edge-1", nodeRecord{Name: "edge-1"}))
		}
		for range 2 {
			as.Close()
			as = newTestAdminServer(t, dir)
			require.NoError(t, as.EnableNodes())
			assert.Equal(t, want, as.NodesAccountID(), "paired: %v", paired)
		}
		as.Close()
	}
}

// No account is made under the name of one the platform or its host finds by
// that name, over any route or by the store's method. Every other name may be
// given twice, as before.
func TestNoSecondAccountOfAReservedName(t *testing.T) {
	f := newVaultFixture(t)
	_, err := f.as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	_, err = f.as.ServiceCredentials("work", "worker")
	require.NoError(t, err)
	f.as.oauthConfig = &OAuthConfig{AllowSelfServiceAccounts: true}
	selfService := func(name string) int {
		t.Helper()
		require.NoError(t, f.as.st.PutOAuthIdentity("temporary", &user.OAuthIdentity{Provider: user.OAuthProviderGoogle, Subject: "s-" + name, Email: strings.ReplaceAll(name, " ", "-") + "@example.com"}))
		rr := httptest.NewRecorder()
		f.as.OAuthCreateAccount(rr, httptest.NewRequest("POST", "/api/v1/oauth/accounts", strings.NewReader(`{"account_name":"`+name+`","oauth_subject":"s-`+name+`"}`)))
		return rr.Code
	}
	accounts := func() int {
		t.Helper()
		all, err := f.as.st.GetAccounts()
		require.NoError(t, err)
		return len(*all)
	}
	before := accounts()
	// Two of them have no account yet: the platform makes those itself.
	for _, name := range []string{systemAccountName, NodesAccountName, FleetAccountName, "ADMIN", "records", "work"} {
		r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/accounts", map[string]any{"name": name}, t)
		assert.Equal(t, http.StatusConflict, r.status, "%s: %s", name, r.body)
		assert.Equal(t, http.StatusConflict, selfService(name), name)
	}
	for _, name := range []string{systemAccountName, "ADMIN", "records", "work"} {
		_, err := f.as.st.NewAccount(user.AccountConfig{Name: name, OperatorID: f.as.OperatorID()})
		assert.ErrorIs(t, err, ErrAccountNameReserved, name)
	}
	assert.Equal(t, before, accounts(), "nothing was made")
	for range 2 {
		assert.Equal(t, http.StatusCreated, f.as_(f.super, f.adminAccount, "POST", "/api/v1/accounts", map[string]any{"name": "a team"}, t).status)
	}
	assert.Equal(t, http.StatusCreated, selfService("a team"))
	require.NoError(t, f.as.EnableNodes(), "the platform's own is made when it is needed")
}

// A name the host reserves is refused to people over both routes before the
// host has an account of it, and the host makes its own all the same, by each
// of the ways it has.
func TestANameTheHostReservesIsTheHostsToUse(t *testing.T) {
	f := newVaultFixture(t)
	f.as.oauthConfig = &OAuthConfig{AllowSelfServiceAccounts: true}
	post := func(name string) int {
		t.Helper()
		return f.as_(f.super, f.adminAccount, "POST", "/api/v1/accounts", map[string]any{"name": name}, t).status
	}
	selfService := func(name string) int {
		t.Helper()
		require.NoError(t, f.as.st.PutOAuthIdentity("temporary", &user.OAuthIdentity{Provider: user.OAuthProviderGoogle, Subject: "s-" + name, Email: name + "@example.com"}))
		rr := httptest.NewRecorder()
		f.as.OAuthCreateAccount(rr, httptest.NewRequest("POST", "/api/v1/oauth/accounts", strings.NewReader(`{"account_name":"`+name+`","oauth_subject":"s-`+name+`"}`)))
		return rr.Code
	}
	require.Equal(t, http.StatusCreated, post("before"), "a name is free until the host reserves it")
	before, err := f.as.st.GetAccountByName("before")
	require.NoError(t, err)

	f.as.ReserveAccountNames("records", "link", "")
	f.as.ReserveAccountNames("before")
	for _, name := range []string{"records", "link", "before", FleetAccountName} {
		assert.Equal(t, http.StatusConflict, post(name), name)
		assert.Equal(t, http.StatusConflict, selfService(name), name)
	}
	assert.Equal(t, http.StatusCreated, post("a-team"))
	assert.Equal(t, http.StatusCreated, selfService("a-team"))
	for _, name := range []string{"records", "link"} {
		ids, err := f.as.st.accountsNamed(name)
		require.NoError(t, err)
		assert.Empty(t, ids, "%s: nothing was made", name)
	}

	id, err := f.as.EnsureHostAccount("records", "")
	require.NoError(t, err)
	assert.NotEmpty(t, id)
	session, err := f.as.NewServiceSession("link", "worker")
	require.NoError(t, err)
	defer session.Close()
	assert.NotEmpty(t, session.Credentials().AccountID)

	// The account that had the name before is one as any: it takes a user, the
	// host finds it, and until the host does it is deleted when asked.
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/users", map[string]any{"account_id": before.ID, "email": "b@example.com", "password": "made-up-password", "roles": []string{user.RoleUser}}, t)
	assert.Equal(t, http.StatusCreated, r.status, string(r.body))
	_, err = f.as.EnsureHostAccount("before", "")
	assert.ErrorIs(t, err, ErrHostAccountTaken)
	assert.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+before.ID, nil, t).status)
	assert.Equal(t, http.StatusConflict, post("before"), "and its name is the host's from then on")
}

// A request for an account that cannot be read makes none.
func TestAnUnreadableRequestMakesNoAccount(t *testing.T) {
	f := newVaultFixture(t)
	before, err := f.as.st.GetAccounts()
	require.NoError(t, err)
	for _, body := range []string{`{`, `{"name":5}`} {
		r := httptest.NewRequest("POST", "/api/v1/accounts", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+f.super.bearer)
		r.Header.Set("X-Blackbox-AccountID", f.adminAccount)
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		assert.Equal(t, http.StatusInternalServerError, rr.Code, body)
	}
	after, err := f.as.st.GetAccounts()
	require.NoError(t, err)
	assert.Equal(t, len(*before), len(*after))
}
