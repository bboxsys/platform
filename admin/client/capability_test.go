package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// heldIdentities is one service on record, with what it holds.
type heldIdentities struct {
	account string
	service *user.User
	held    map[string]bool
	err     error
	asked   []string
}

func (h *heldIdentities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	if accountID == h.account && publicKey == h.service.PublicKey {
		return h.service, nil
	}
	return &user.User{}, nil
}

func (h *heldIdentities) HasCapability(accountID, publicKey, capability string) (bool, error) {
	h.asked = append(h.asked, accountID+" "+publicKey+" "+capability)
	if h.err != nil {
		return true, h.err // an answer beside an error is none
	}
	return accountID == h.account && publicKey == h.service.PublicKey && h.held[capability], nil
}

// identitiesOnly hides the capabilities of a heldIdentities.
type identitiesOnly struct{ ids *heldIdentities }

func (o identitiesOnly) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	return o.ids.GetUserByPublicKey(accountID, publicKey)
}

func newHeld(t *testing.T) (*heldIdentities, string) {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	account, err := kp.PublicKey()
	require.NoError(t, err)
	svc, err := user.NewService(&user.UserConfig{AccountID: account, Name: "worker"}, kp)
	require.NoError(t, err)
	tok, err := svc.IssueToken(kp, nil, time.Now().Add(time.Hour))
	require.NoError(t, err)
	return &heldIdentities{account: account, service: &user.User{UserBase: svc.UserBase}, held: map[string]bool{"jobs.run": true}}, tok
}

func callAs(auth *Auth, account, bearer, capability string) (rr *httptest.ResponseRecorder, reached bool) {
	id := NewID(IDConfig{Logger: auth.l})
	h := id.Middleware(auth.RequireCapability(capability, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Blackbox-AccountID", account)
	r.Header.Set("Authorization", bearer)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr, reached
}

// TestRequireCapabilityAsksTheLookup: the lookup is asked about the token's
// subject in the account that signed it; an error is a 503 that says to ask
// again and lets nobody through; and an Auth without a lookup, or without
// identities, lets nobody through.
func TestRequireCapabilityAsksTheLookup(t *testing.T) {
	l := logger.NewLogger("unit_testing", "client")
	ids, tok := newHeld(t)
	config := AuthConfig{Identities: ids, Logger: l, TrustedAccounts: []string{ids.account}}

	rr, reached := callAs(NewAuth(config), ids.account, "Bearer "+tok, "jobs.run")
	assert.Equal(t, http.StatusNoContent, rr.Code)
	assert.True(t, reached)
	assert.Equal(t, []string{ids.account + " " + ids.service.PublicKey + " jobs.run"}, ids.asked)

	for name, c := range map[string]struct {
		config     func(AuthConfig) AuthConfig
		capability string
		bearer     string
		status     int
	}{
		"another capability":       {nil, "jobs.stop", "Bearer " + tok, http.StatusForbidden},
		"a route that names none":  {nil, "", "Bearer " + tok, http.StatusForbidden},
		"a pattern":                {nil, "jobs.*", "Bearer " + tok, http.StatusForbidden},
		"no lookup":                {func(a AuthConfig) AuthConfig { a.Identities = identitiesOnly{ids}; return a }, "jobs.run", "Bearer " + tok, http.StatusForbidden},
		"a lookup, no identities":  {func(a AuthConfig) AuthConfig { a.Identities, a.Capabilities = nil, ids; return a }, "jobs.run", "Bearer " + tok, http.StatusForbidden},
		"an account not trusted":   {func(a AuthConfig) AuthConfig { a.TrustedAccounts = nil; return a }, "jobs.run", "Bearer " + tok, http.StatusUnauthorized},
		"a password":               {nil, "jobs.run", "Basic dTpw", http.StatusUnauthorized},
		"a token that is not one":  {nil, "jobs.run", "Bearer nothing", http.StatusUnauthorized},
		"an API key, without keys": {nil, "jobs.run", "Bearer bbk_nothing", http.StatusUnauthorized},
	} {
		a := config
		if c.config != nil {
			a = c.config(a)
		}
		ids.held[""], ids.held["jobs.*"] = true, true
		rr, reached := callAs(NewAuth(a), ids.account, c.bearer, c.capability)
		assert.Equal(t, c.status, rr.Code, name)
		assert.False(t, reached, name)
	}
	delete(ids.held, "")

	// A lookup of its own beside identities that know none.
	own := config
	own.Identities, own.Capabilities = identitiesOnly{ids}, ids
	_, reached = callAs(NewAuth(own), ids.account, "Bearer "+tok, "jobs.run")
	assert.True(t, reached)

	for _, err := range []error{fmt.Errorf("asking: %w", ErrIdentitiesUnavailable), errors.New("anything else")} {
		ids.err = err
		rr, reached = callAs(NewAuth(config), ids.account, "Bearer "+tok, "jobs.run")
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Equal(t, "5", rr.Header().Get("Retry-After"))
		assert.Equal(t, UnavailableBody, strings.TrimSpace(rr.Body.String()))
		assert.False(t, reached)
	}
}

// TestHasCapabilityNeedsTheBearerCheck: asked of a request no wrapper
// checked, whatever its headers say, it is no.
func TestHasCapabilityNeedsTheBearerCheck(t *testing.T) {
	ids, tok := newHeld(t)
	auth := NewAuth(AuthConfig{Identities: ids, Logger: logger.NewLogger("unit_testing", "client"), TrustedAccounts: []string{ids.account}})
	id := NewID(IDConfig{Logger: auth.l})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Blackbox-AccountID", ids.account)
	r.Header.Set("X-Blackbox-UserID", ids.service.PublicKey)
	r.Header.Set("Authorization", "Bearer "+tok)
	id.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held, err := auth.HasCapability(r, "jobs.run")
		assert.NoError(t, err)
		assert.False(t, held)
	})).ServeHTTP(httptest.NewRecorder(), r)
	assert.Empty(t, ids.asked)
}

func TestValidCapability(t *testing.T) {
	for _, s := range []string{"agents.manage", "gateway.keys", "jobs.run", "a.b", "app2.read_all.more1", "a." + strings.Repeat("b", 62)} {
		assert.True(t, ValidCapability(s), s)
	}
	for _, s := range []string{"", "agents", "agents.", ".manage", "Agents.manage", "agents.*", "*", ">", "agents.manage ", "agents.manage\n", "a b.c", "1a.b", "a.1b", "a..b", "a_b.c", "a." + strings.Repeat("b", 63)} {
		assert.False(t, ValidCapability(s), "%q", s)
	}
}
