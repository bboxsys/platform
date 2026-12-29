package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const resolveRoute = "/api/v1/identities/resolve"

// resolveFixture is the vault fixture with a service that may resolve, one
// that holds another capability and one that holds none.
type resolveFixture struct {
	*vaultFixture
	resolver, keys, plain *user.Service
}

func (f *vaultFixture) namedService(t *testing.T, account, name string) *user.Service {
	t.Helper()
	sv, err := f.as.Store().NewService(&user.UserConfig{AccountID: account, Name: name})
	require.NoError(t, err)
	return sv
}

func (f *vaultFixture) bearerOfService(t *testing.T, account string, sv *user.Service) string {
	t.Helper()
	token, _, err := f.as.mintServiceToken(account, sv)
	require.NoError(t, err)
	return token
}

func (f *vaultFixture) holdCapabilities(t *testing.T, account string, held map[*user.Service][]string) {
	t.Helper()
	var list []processIdentity
	for sv, capabilities := range held {
		list = append(list, processIdentity{Process: "p-" + sv.Name, AccountID: account, Service: sv.Name, PublicKey: sv.PublicKey, Capabilities: capabilities})
	}
	require.NoError(t, f.as.st.setProcessIdentities(list))
}

func newResolveFixture(t *testing.T) *resolveFixture {
	t.Helper()
	f := &resolveFixture{vaultFixture: newVaultFixture(t)}
	f.resolver = f.namedService(t, f.adminAccount, "resolver")
	f.keys = f.namedService(t, f.adminAccount, "keys")
	f.plain = f.namedService(t, f.adminAccount, "plain")
	f.holdCapabilities(t, f.adminAccount, map[*user.Service][]string{
		f.resolver: {CapabilityIdentitiesResolve, "example.read"},
		f.keys:     {CapabilityGatewayKeys},
	})
	return f
}

func (f *resolveFixture) resolve(t *testing.T, body any) vaultReply {
	t.Helper()
	return f.do(t, f.bearerOfService(t, f.adminAccount, f.resolver), f.adminAccount, "POST", resolveRoute, body)
}

func (f *resolveFixture) answer(t *testing.T, q client.ResolveRequest) client.ResolveAnswer {
	t.Helper()
	r := f.resolve(t, q)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var a client.ResolveAnswer
	r.decode(t, &a)
	return a
}

// apiKey makes a key of an identity and returns its secret.
func (f *vaultFixture) apiKeyOf(t *testing.T, account, publicKey, kind, id string, readOnly bool) (apiKeyRecord, string) {
	t.Helper()
	k, secret, err := f.as.st.addAPIKey(apiKeyRecord{Name: "k", Account: account, PublicKey: publicKey, Kind: kind, Identity: id, ReadOnly: readOnly}, 0)
	require.NoError(t, err)
	return k, secret
}

func TestTheResolveRouteAnswersWhoIsOnRecordAndNothingMore(t *testing.T) {
	f := newResolveFixture(t)
	agent, _ := f.agentToken(t, f.tenant, "reader")
	sv := f.namedService(t, f.tenant, "writer")
	member := f.member.user

	a := f.answer(t, client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{
		sv.PublicKey, "UNKNOWN", member.PublicKey, agent.PublicKey, member.PublicKey, f.otherAdmin.user.PublicKey}})
	require.Equal(t, &client.ResolvedAccount{ID: f.tenant, Name: "tenant"}, a.Account)
	require.Len(t, a.Identities, 3, "in the order asked, once each; a key of another account is nobody's here")
	assert.Equal(t, client.ResolvedIdentity{AccountID: f.tenant, PublicKey: sv.PublicKey, Kind: IdentityKindService, ID: sv.ID,
		Name: "writer", FirstName: "writer", Roles: []string{}, Capabilities: []string{}}, a.Identities[0])
	assert.Equal(t, client.ResolvedIdentity{AccountID: f.tenant, PublicKey: member.PublicKey, Kind: IdentityKindUser, ID: member.ID,
		Email: member.Email, Name: member.Email, Roles: []string{user.RoleUser}, Capabilities: []string{}}, a.Identities[1])
	assert.Equal(t, client.ResolvedIdentity{AccountID: f.tenant, PublicKey: agent.PublicKey, Kind: IdentityKindAgent, ID: agent.ID,
		Name: "reader", FirstName: "reader.example.com", Roles: []string{}, Capabilities: []string{}}, a.Identities[2])

	// The bytes hold the fields of the contract and no seed, token or claim.
	r := f.resolve(t, client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{member.PublicKey, sv.PublicKey, agent.PublicKey}})
	for _, secret := range []string{member.Seed, sv.Seed, agent.Seed, "enc2", "claims", "seed", "token\"", "permissions", "password"} {
		assert.NotContains(t, string(r.body), secret)
	}
	var raw struct {
		Identities []map[string]any `json:"identities"`
	}
	r.decode(t, &raw)
	keys := []string{}
	for k := range raw.Identities[0] {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"account_id", "public_key", "kind", "id", "email", "name", "first_name", "last_name", "roles",
		"tokens_valid_after", "capabilities", "key_id", "read_only"}, keys)

	// By name, services alone.
	a = f.answer(t, client.ResolveRequest{AccountID: f.adminAccount, Services: []string{"resolver", "nobody", "keys"}})
	require.Len(t, a.Identities, 2)
	assert.Equal(t, f.resolver.PublicKey, a.Identities[0].PublicKey)
	assert.Equal(t, []string{"example.read", CapabilityIdentitiesResolve}, a.Identities[0].Capabilities)
	assert.Equal(t, f.keys.PublicKey, a.Identities[1].PublicKey)
	assert.Empty(t, f.answer(t, client.ResolveRequest{AccountID: f.tenant, Services: []string{"reader", member.Email}}).Identities)

	// The account alone, and one that is not there.
	a = f.answer(t, client.ResolveRequest{AccountID: f.other})
	assert.Equal(t, &client.ResolvedAccount{ID: f.other, Name: "other"}, a.Account)
	assert.Empty(t, a.Identities)
	for _, account := range []string{"ANOWHERE", f.tenant + ":user"} {
		r = f.resolve(t, client.ResolveRequest{AccountID: account, PublicKeys: []string{member.PublicKey}})
		assert.Equal(t, `{"account":null,"identities":[]}`, strings.TrimSpace(string(r.body)))
	}
}

func TestADeletedIdentityIsNobodyAndARevocationIsTold(t *testing.T) {
	f := newResolveFixture(t)
	member := f.member.user
	ask := client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{member.PublicKey}}
	assert.Zero(t, f.answer(t, ask).Identities[0].TokensValidAfter)
	at, err := f.as.revokeUserSessions(f.tenant, member)
	require.NoError(t, err)
	assert.Equal(t, at, f.answer(t, ask).Identities[0].TokensValidAfter, "a token issued before is refused by who asked")
	require.NoError(t, f.as.st.DeleteUser(f.tenant, member.ID))
	assert.Empty(t, f.answer(t, ask).Identities)
}

func TestWithoutTheCapabilityTheResolveRouteTellsNothing(t *testing.T) {
	f := newResolveFixture(t)
	_, agentBearer := f.agentToken(t, f.adminAccount, "reader")
	_, holdersKey := f.apiKeyOf(t, f.adminAccount, f.resolver.PublicKey, IdentityKindService, f.resolver.ID, false)
	gone := f.namedService(t, f.adminAccount, "gone")
	goneBearer := f.bearerOfService(t, f.adminAccount, gone)
	require.NoError(t, f.as.st.DeleteService(f.adminAccount, gone.ID))

	exists := client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{f.member.user.PublicKey}}
	doesNot := client.ResolveRequest{AccountID: "ANOWHERE", PublicKeys: []string{"UNOBODY"}}
	for name, c := range map[string]struct {
		bearer string
		status int
	}{
		"a service with none":             {f.bearerOfService(t, f.adminAccount, f.plain), http.StatusForbidden},
		"a service with another":          {f.bearerOfService(t, f.adminAccount, f.keys), http.StatusForbidden},
		"a super administrator":           {f.super.bearer, http.StatusForbidden},
		"an agent":                        {agentBearer, http.StatusForbidden},
		"an API key of a holder":          {holdersKey, http.StatusForbidden},
		"a service that is not on record": {goneBearer, http.StatusUnauthorized},
		"nobody":                          {"", http.StatusUnauthorized},
	} {
		first := f.do(t, c.bearer, f.adminAccount, "POST", resolveRoute, exists)
		assert.Equal(t, c.status, first.status, name)
		for what, body := range map[string]any{"nobody asked": doesNot, "no question": map[string]any{}, "no JSON": "x"} {
			again := f.do(t, c.bearer, f.adminAccount, "POST", resolveRoute, body)
			assert.Equal(t, first.status, again.status, "%s, %s", name, what)
			assert.Equal(t, string(first.body), string(again.body), "%s, %s: the same bytes", name, what)
		}
	}
	// A capability taken away counts at the next request.
	f.holdCapabilities(t, f.adminAccount, nil)
	assert.Equal(t, http.StatusForbidden, f.resolve(t, exists).status)
}

func TestAnAPIKeyNobodyHasAnswersTheSameWhateverItIs(t *testing.T) {
	f := newResolveFixture(t)
	member := f.member.user
	k, secret := f.apiKeyOf(t, f.tenant, member.PublicKey, IdentityKindUser, member.ID, true)
	a := f.answer(t, client.ResolveRequest{APIKey: secret})
	require.Len(t, a.Identities, 1)
	assert.Equal(t, f.tenant, a.Account.ID)
	assert.Equal(t, k.ID, a.Identities[0].KeyID)
	assert.True(t, a.Identities[0].ReadOnly)
	assert.Equal(t, member.Email, a.Identities[0].Email)
	var stored apiKeyRecord
	require.NoError(t, f.as.st.GetOne(apiKeyRecordPrefix+k.Hash, &stored))
	assert.NotNil(t, stored.LastUsedAt, "its use is recorded as in process")

	// A key never has a capability, though its identity does.
	_, ofService := f.apiKeyOf(t, f.adminAccount, f.resolver.PublicKey, IdentityKindService, f.resolver.ID, false)
	assert.Empty(t, f.answer(t, client.ResolveRequest{APIKey: ofService}).Identities[0].Capabilities)

	revoked, revokedSecret := f.apiKeyOf(t, f.tenant, member.PublicKey, IdentityKindUser, member.ID, false)
	ok, err := f.as.st.deleteAPIKey(revoked.ID, func(apiKeyRecord) bool { return true })
	require.NoError(t, err)
	require.True(t, ok)
	expired, expiredSecret := f.apiKeyOf(t, f.tenant, member.PublicKey, IdentityKindUser, member.ID, false)
	past := time.Now().Add(-time.Hour)
	expired.ExpiresAt = &past
	require.NoError(t, f.as.st.PutOne(apiKeyRecordPrefix+expired.Hash, expired))
	unknown, _, err := newAPIKey()
	require.NoError(t, err)
	sv := f.namedService(t, f.tenant, "gone")
	_, ofNobody := f.apiKeyOf(t, f.tenant, sv.PublicKey, IdentityKindService, sv.ID, false)
	require.NoError(t, f.as.st.DeleteService(f.tenant, sv.ID))
	secrets := map[string]string{"revoked": revokedSecret, "expired": expiredSecret, "unknown": unknown, "of an identity that is gone": ofNobody, "malformed": "bbk_x"}
	for what, secret := range secrets {
		r := f.resolve(t, client.ResolveRequest{APIKey: secret})
		assert.Equal(t, http.StatusOK, r.status, what)
		assert.Equal(t, `{"account":null,"identities":[]}`, strings.TrimSpace(string(r.body)), what)
	}
	f.as.resolves.flush(f.as.logResolved)
	f.noLeak(t, []string{secret, ofService, revokedSecret, expiredSecret, unknown, ofNobody})
}

func TestUnknownAPIKeysAreBoundedPerCaller(t *testing.T) {
	f := newResolveFixture(t)
	clock := newTestClock()
	f.as.resolves.now = clock.now
	member := f.member.user
	_, used := f.apiKeyOf(t, f.tenant, member.PublicKey, IdentityKindUser, member.ID, false)
	_, fresh := f.apiKeyOf(t, f.tenant, member.PublicKey, IdentityKindUser, member.ID, false)
	require.Len(t, f.answer(t, client.ResolveRequest{APIKey: used}).Identities, 1)

	guess := func() vaultReply {
		secret, _, err := newAPIKey()
		require.NoError(t, err)
		return f.resolve(t, client.ResolveRequest{APIKey: secret})
	}
	for n := range unknownAPIKeys {
		require.Equal(t, http.StatusOK, guess().status, "guess %d", n)
	}
	// Past the bound a key that is somebody's and one that is not answer the
	// same, so the route tells nothing of either.
	refused := guess()
	require.Equal(t, http.StatusTooManyRequests, refused.status)
	unseen := f.resolve(t, client.ResolveRequest{APIKey: fresh})
	assert.Equal(t, refused.status, unseen.status)
	assert.Equal(t, string(refused.body), string(unseen.body))
	// What is in use goes on, and so do the other questions.
	assert.Len(t, f.answer(t, client.ResolveRequest{APIKey: used}).Identities, 1)
	assert.Len(t, f.answer(t, client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{member.PublicKey}}).Identities, 1)
	assert.Equal(t, http.StatusTooManyRequests, guess().status, "a known key gives nothing back")
	// The bound is the caller's own.
	second := f.namedService(t, f.adminAccount, "second")
	f.holdCapabilities(t, f.adminAccount, map[*user.Service][]string{f.resolver: {CapabilityIdentitiesResolve}, second: {CapabilityIdentitiesResolve}})
	r := f.do(t, f.bearerOfService(t, f.adminAccount, second), f.adminAccount, "POST", resolveRoute, client.ResolveRequest{APIKey: fresh})
	assert.Equal(t, http.StatusOK, r.status)

	clock.add(time.Second)
	assert.Len(t, f.answer(t, client.ResolveRequest{APIKey: fresh}).Identities, 1, "refilled")

	refusals := map[string]int{}
	f.as.resolves.flush(func(caller string, _, _, refused int) { refusals[caller] = refused })
	assert.Equal(t, map[string]int{f.resolver.PublicKey: 3, second.PublicKey: 0}, refusals)
	f.noLeak(t, []string{used, fresh})
}

func TestTheResolveRouteTakesOneQuestionAtATime(t *testing.T) {
	f := newResolveFixture(t)
	many := make([]string, maxResolved+1)
	for n := range many {
		many[n] = fmt.Sprintf("U%d", n)
	}
	for name, body := range map[string]any{
		"none":                    map[string]any{},
		"keys without an account": map[string]any{"public_keys": []string{"U1"}},
		"names without one":       map[string]any{"services": []string{"x"}},
		"a key with an account":   map[string]any{"api_key": "bbk_x", "account_id": f.tenant},
		"a key with keys":         map[string]any{"api_key": "bbk_x", "public_keys": []string{"U1"}},
		"keys and names":          map[string]any{"account_id": f.tenant, "public_keys": []string{"U1"}, "services": []string{"x"}},
		"too many keys":           map[string]any{"account_id": f.tenant, "public_keys": many},
		"too many names":          map[string]any{"account_id": f.tenant, "services": many},
		"too large":               map[string]any{"account_id": f.tenant, "public_keys": []string{strings.Repeat("U", resolveBodyLimit)}},
		"no object":               "x",
	} {
		assert.Equal(t, http.StatusBadRequest, f.resolve(t, body).status, name)
	}
	assert.Equal(t, http.StatusOK, f.resolve(t, map[string]any{"account_id": f.tenant, "public_keys": many[:maxResolved]}).status)
}

func TestTheLineOfAMinuteCountsPerCaller(t *testing.T) {
	f := newResolveFixture(t)
	for range 3 {
		f.answer(t, client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{f.member.user.PublicKey, "UNOBODY"}})
	}
	f.as.resolves.flush(f.as.logResolved)
	var line map[string]any
	assert.Eventually(t, func() bool {
		n := 0
		for l := range strings.SplitSeq(f.logs.all(), "\n") {
			if strings.Contains(l, "identities resolved") {
				n++
				require.NoError(t, json.Unmarshal([]byte(l), &line))
			}
		}
		return n == 1
	}, 5*time.Second, 5*time.Millisecond)
	text, err := json.Marshal(line)
	require.NoError(t, err)
	assert.Contains(t, string(text), f.resolver.PublicKey)
	assert.NotContains(t, string(text), f.member.user.PublicKey, "who was asked about is not told")
	assert.NotContains(t, string(text), f.member.user.Email)
	f.as.resolves.mu.Lock()
	defer f.as.resolves.mu.Unlock()
	assert.Zero(t, f.as.resolves.callers[f.resolver.PublicKey].asked)
}
