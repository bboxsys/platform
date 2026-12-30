package admin

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signingIdP is an identity provider in the test's process: its token
// endpoint answers an id_token signed with its own key for the claims the
// test sets, with the nonce of the state the test names.
type signingIdP struct {
	srv    *httptest.Server
	issuer string
	key    *rsa.PrivateKey

	mu       sync.Mutex
	clientID string
	claims   map[string]any
	redirect string // the redirect_uri of the last code exchange
	during   func() // runs once, while the next code is exchanged
}

// newSigningIdP serves a provider whose id_tokens name issuer and puts it
// in the admin's cache under that issuer.
func newSigningIdP(t *testing.T, as *AdminServer, issuer string) *signingIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p := &signingIdP{issuer: issuer, key: key}
	b64 := base64.RawURLEncoding.EncodeToString
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
				"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
			}}})
		case "/token":
			p.mu.Lock()
			p.redirect = r.PostFormValue("redirect_uri")
			during := p.during
			p.during = nil
			p.mu.Unlock()
			if during != nil {
				during()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "made-up-access", "token_type": "Bearer", "expires_in": 60, "id_token": p.idToken(t)})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	prov := (&oidc.ProviderConfig{
		IssuerURL: issuer,
		AuthURL:   p.srv.URL + "/authorize",
		TokenURL:  p.srv.URL + "/token",
		JWKSURL:   p.srv.URL + "/keys",
		Algorithms: []string{
			oidc.RS256,
		},
	}).NewProvider(context.Background())
	as.oidc.mu.Lock()
	as.oidc.cache[issuer] = prov
	as.oidc.mu.Unlock()
	return p
}

// assert sets what the next id_token says: the client it is for, the
// subject, the e-mail and whether it is verified, and the nonce.
func (p *signingIdP) assert(clientID, subject, email string, verified bool, nonce string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clientID = clientID
	p.claims = map[string]any{"sub": subject, "email": email, "email_verified": verified, "nonce": nonce}
}

// meanwhile has f run once, while the next code is exchanged.
func (p *signingIdP) meanwhile(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.during = f
}

func (p *signingIdP) idToken(t *testing.T) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	b64 := base64.RawURLEncoding.EncodeToString
	claims := map[string]any{"iss": p.issuer, "aud": p.clientID, "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix()}
	for k, v := range p.claims {
		claims[k] = v
	}
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	signing := b64(header) + "." + b64(body)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Error(err)
	}
	return signing + "." + b64(sig)
}

// TestOIDCInvitationCreatesItsInviteeOnly: a sign-in that carries an
// invitation creates the invited user in the invitation's account and
// nothing else. A connection of another account cannot carry it, neither at
// authorize nor at the callback; the provider must assert the invited
// e-mail as verified; a user already on record is never linked through it
// (409, as a redemption answers). The invitation creates its invitee even
// when the connection does not provision on its own. Google's sign-in,
// whose provider is no tenant's, still takes an invitation to any account.
func TestOIDCInvitationCreatesItsInviteeOnly(t *testing.T) {
	f := newVaultFixture(t)
	as := f.as
	accountB := makeAccount(t, as, "tenant-b")
	accountC := f.tenant // has admin@tenant.example.com, an administrator

	const issuerB = "https://idp-b.example.com"
	const issuerC = "https://idp-c.example.com"
	idpB := newSigningIdP(t, as, issuerB)
	idpC := newSigningIdP(t, as, issuerC)
	connB := user.NewOIDCConnection(accountB, "tenant-b-sso", issuerB, "client-b", "secret-b", "https://console.example.com/api/v1/oidc/tenant-b-sso/callback")
	require.NoError(t, as.Store().PutOIDCConnection(accountB, connB))
	connC := user.NewOIDCConnection(accountC, "tenant-c-sso", issuerC, "client-c", "secret-c", "https://console.example.com/api/v1/oidc/tenant-c-sso/callback")
	connC.AutoProvision = false
	require.NoError(t, as.Store().PutOIDCConnection(accountC, connC))

	invite := func(account, email string, roles ...string) *user.Invitation {
		t.Helper()
		inv, err := user.NewInvitation(&user.InvitationConfig{Email: email, Roles: roles}, account, "inviter")
		require.NoError(t, err)
		require.NoError(t, as.Store().PutInvitation(inv))
		return inv
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rr
	}
	authorize := func(slug string, inv *user.Invitation) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"invite_token": inv.Token, "return_to": "/oauth/callback"})
		return post("/api/v1/oidc/"+slug+"/authorize", string(body))
	}
	// started reads the state an authorize answer carries.
	started := func(rr *httptest.ResponseRecorder) *user.OAuthState {
		t.Helper()
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
		u, err := url.Parse(body["url"])
		require.NoError(t, err)
		st, err := as.Store().GetOAuthState(u.Query().Get("state"))
		require.NoError(t, err)
		return st
	}
	// callback completes the sign-in of state and answers the session, or
	// nil when the sign-in failed.
	callback := func(slug string, st *user.OAuthState) *SessionResponse {
		t.Helper()
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/oidc/"+slug+"/callback?code=made-up-code&state="+url.QueryEscape(st.State), nil))
		require.Equal(t, http.StatusFound, rr.Code, rr.Body.String())
		loc := rr.Header().Get("Location")
		_, frag, _ := strings.Cut(loc, "#")
		enc, ok := strings.CutPrefix(frag, "session=")
		if !ok {
			assert.Equal(t, "oidc_error=sign_in_failed", frag)
			return nil
		}
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		require.NoError(t, err)
		var resp SessionResponse
		require.NoError(t, json.Unmarshal(raw, &resp))
		return &resp
	}
	pending := func(inv *user.Invitation) {
		t.Helper()
		got, err := as.Store().GetInvitationByToken(inv.Token)
		require.NoError(t, err)
		assert.Equal(t, user.InvitationPending, got.Status)
		assert.Empty(t, got.AcceptedBy)
	}
	noUser := func(email string) {
		t.Helper()
		u, _, err := as.Store().GetUserByEmail(email)
		assert.True(t, err != nil || u == nil || u.ID == "", "no user %s", email)
	}

	t.Run("another account's connection", func(t *testing.T) {
		toC := invite(accountC, "lowly2@example.com", user.RoleUser)
		rr := authorize("tenant-b-sso", toC)
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.JSONEq(t, `{"error":"the invitation is not for this connection's account"}`, rr.Body.String())
		toAdmin := invite(f.adminAccount, "lowly@example.com", user.RoleUser)
		assert.Equal(t, http.StatusBadRequest, authorize("tenant-b-sso", toAdmin).Code)

		// A state that carries it anyway (stored before this check) is
		// refused at the callback.
		for _, inv := range []*user.Invitation{toC, toAdmin} {
			for _, email := range []string{"admin@tenant.example.com", "root@admin.example.com", inv.Email} {
				st := user.NewOIDCState("made-up-state-"+inv.ID+email, accountB, "made-up-nonce", "/oauth/callback", inv.Token)
				require.NoError(t, as.Store().PutOAuthState(st))
				idpB.assert("client-b", "sub-"+email, email, true, st.Nonce)
				assert.Nil(t, callback("tenant-b-sso", st), email)
			}
			pending(inv)
		}
		noUser("lowly2@example.com")
		noUser("lowly@example.com")
	})

	t.Run("an e-mail the invitation does not name", func(t *testing.T) {
		inv := invite(accountC, "invitee@example.com", user.RoleUser)
		for _, c := range []struct {
			email    string
			verified bool
		}{{"admin@tenant.example.com", true}, {"someone@example.com", true}, {"invitee@example.com", false}, {"", true}} {
			st := started(authorize("tenant-c-sso", inv))
			idpC.assert("client-c", "sub-x", c.email, c.verified, st.Nonce)
			assert.Nil(t, callback("tenant-c-sso", st), "%s verified %v", c.email, c.verified)
		}
		pending(inv)
		admin, _, err := as.Store().GetUserByEmail("admin@tenant.example.com")
		require.NoError(t, err)
		assert.Empty(t, admin.OAuthSubject, "never linked")
	})

	t.Run("a user already on record", func(t *testing.T) {
		inv := invite(accountC, "member@tenant.example.com", user.RoleAdministrator)
		st := started(authorize("tenant-c-sso", inv))
		idpC.assert("client-c", "sub-member", "member@tenant.example.com", true, st.Nonce)
		assert.Nil(t, callback("tenant-c-sso", st))
		pending(inv)
		member, _, err := as.Store().GetUserByEmail("member@tenant.example.com")
		require.NoError(t, err)
		assert.Equal(t, []string{user.RoleUser}, member.Roles)
		assert.Empty(t, member.OAuthSubject, "never linked")
	})

	t.Run("the invitee, without auto-provisioning", func(t *testing.T) {
		inv := invite(accountC, "sso.user@example.com", user.RoleUser)
		st := started(authorize("tenant-c-sso", inv))
		idpC.assert("client-c", "sub-sso-user", "SSO.User@example.com", true, st.Nonce)
		resp := callback("tenant-c-sso", st)
		require.NotNil(t, resp)
		assert.Equal(t, accountC, resp.User.AccountID)
		assert.Equal(t, []string{user.RoleUser}, resp.User.Roles)
		assert.True(t, resp.IsNewUser)
		assert.False(t, resp.IsSuperAdmin)
		got, err := as.Store().GetInvitationByToken(inv.Token)
		require.NoError(t, err)
		assert.Equal(t, user.InvitationAccepted, got.Status)
		assert.Equal(t, resp.User.ID, got.AcceptedBy)

		// Accepted: it carries no second sign-in.
		assert.Equal(t, http.StatusBadRequest, authorize("tenant-c-sso", inv).Code)
		// Without an invitation the connection does not provision.
		st = started(post("/api/v1/oidc/tenant-c-sso/authorize", `{}`))
		idpC.assert("client-c", "sub-stranger", "stranger@example.com", true, st.Nonce)
		assert.Nil(t, callback("tenant-c-sso", st))
		noUser("stranger@example.com")
	})

	t.Run("google takes an invitation to any account", func(t *testing.T) {
		as.oauthConfig = &OAuthConfig{Enabled: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}
		google := newSigningIdP(t, as, user.GoogleIssuerURL)
		googleCallback := func(st *user.OAuthState) (*SessionResponse, int) {
			body, _ := json.Marshal(map[string]string{"code": "made-up-code", "state": st.State})
			rr := post("/api/v1/oauth/google/callback", string(body))
			if rr.Code != http.StatusOK {
				return nil, rr.Code
			}
			var resp SessionResponse
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
			return &resp, rr.Code
		}
		googleState := func(inv *user.Invitation) *user.OAuthState {
			body, _ := json.Marshal(map[string]string{"invite_token": inv.Token})
			return started(post("/api/v1/oauth/google/authorize", string(body)))
		}

		inv := invite(accountB, "google.user@example.com", user.RoleUser)
		st := googleState(inv)
		google.assert("google-client", "g-admin", "admin@tenant.example.com", true, st.Nonce)
		_, code := googleCallback(st)
		assert.Equal(t, http.StatusForbidden, code, "an e-mail the invitation does not name")
		pending(inv)

		st = googleState(inv)
		google.assert("google-client", "g-1", "google.user@example.com", true, st.Nonce)
		resp, code := googleCallback(st)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, accountB, resp.User.AccountID)

		again := invite(accountC, "admin@tenant.example.com", user.RoleUser)
		st = googleState(again)
		google.assert("google-client", "g-2", "admin@tenant.example.com", true, st.Nonce)
		_, code = googleCallback(st)
		assert.Equal(t, http.StatusConflict, code, "a user on record")
		pending(again)
	})
}
