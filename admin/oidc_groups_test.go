package admin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedGroups reads the user's groups from its record.
func storedGroups(t *testing.T, as *AdminServer, account, userID string) []string {
	t.Helper()
	u, err := as.Store().GetUserByID(account, userID)
	require.NoError(t, err)
	require.Equal(t, userID, u.ID)
	return u.Groups
}

// setGroups writes the user's groups as a federated sign-in would.
func setGroups(t *testing.T, as *AdminServer, account, userID string, groups ...string) {
	t.Helper()
	_, err := as.Store().UpdateUser(account, userID, func(cur *user.User) error {
		cur.Groups = groups
		return nil
	})
	require.NoError(t, err)
}

// TestFederatedSignInKeepsTheGroups signs users in through the routes of a
// provider: a first sign-in, a later one, one linked by e-mail, one with an
// invitation and Google's all leave the groups of their token, cleaned, on
// the user and in the answer, with role mappings and without; a token
// without groups empties them.
func TestFederatedSignInKeepsTheGroups(t *testing.T) {
	f := newVaultFixture(t)
	as := f.as
	const issuer = "https://idp.example.com"
	idp := newSigningIdP(t, as, issuer)
	conn := user.NewOIDCConnection(f.tenant, "tenant-sso", issuer, "client", "secret", "https://console.example.com/api/v1/oidc/tenant-sso/callback")
	conn.AutoProvision = true

	send := func(method, path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rr
	}
	say := func(p *signingIdP, client, subject, email, nonce string, groups any) {
		p.assert(client, subject, email, true, nonce)
		if groups != nil {
			p.mu.Lock()
			p.claims["groups"] = groups
			p.mu.Unlock()
		}
	}
	newState := func(account, invite string) *user.OAuthState {
		t.Helper()
		key, err := randomToken()
		require.NoError(t, err)
		st := user.NewOIDCState(key, account, "nonce-"+key, "/oauth/callback", invite)
		require.NoError(t, as.Store().PutOAuthState(st))
		return st
	}
	signIn := func(subject, email, invite string, groups any) *SessionResponse {
		t.Helper()
		st := newState(f.tenant, invite)
		say(idp, "client", subject, email, st.Nonce, groups)
		rr := send(http.MethodGet, "/api/v1/oidc/tenant-sso/callback?code=made-up&state="+url.QueryEscape(st.State), "")
		require.Equal(t, http.StatusFound, rr.Code, rr.Body.String())
		_, enc, ok := strings.Cut(rr.Header().Get("Location"), "#session=")
		require.True(t, ok, rr.Header().Get("Location"))
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		require.NoError(t, err)
		var resp SessionResponse
		require.NoError(t, json.Unmarshal(raw, &resp))
		return &resp
	}
	invite := func(email string) string {
		t.Helper()
		inv, err := user.NewInvitation(&user.InvitationConfig{Email: email, Roles: []string{user.RoleUser}}, f.tenant, "inviter")
		require.NoError(t, err)
		require.NoError(t, as.Store().PutInvitation(inv))
		return inv.Token
	}

	for _, c := range []struct {
		name     string
		mappings map[string]string
		// role is what the group "bosses" gives a user who had none of
		// their own.
		role string
	}{
		{"without role mappings", nil, user.RoleUser},
		{"with role mappings", map[string]string{"bosses": user.RoleAdministrator}, user.RoleAdministrator},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn.GroupRoleMappings = c.mappings
			require.NoError(t, as.Store().PutOIDCConnection(f.tenant, conn))
			mark := map[bool]string{false: "plain", true: "mapped"}[c.mappings != nil]
			said := []string{" bosses ", "bosses", "", "family", "bosses"}
			kept := []string{"bosses", "family"}
			check := func(resp *SessionResponse, want []string) {
				t.Helper()
				assert.Equal(t, want, resp.User.Groups, "the answer")
				assert.Equal(t, want, storedGroups(t, as, f.tenant, resp.User.ID), "the record")
				payload, err := base64.RawURLEncoding.DecodeString(strings.Split(resp.Token, ".")[1])
				require.NoError(t, err)
				assert.NotContains(t, string(payload), "family", "the session token")
			}

			// A first sign-in, then later ones.
			email := "first@" + mark + ".example.com"
			resp := signIn("first-"+mark, email, "", said)
			assert.True(t, resp.IsNewUser)
			check(resp, kept)
			resp = signIn("first-"+mark, email, "", []string{"staff"})
			assert.False(t, resp.IsNewUser)
			check(resp, []string{"staff"})
			check(signIn("first-"+mark, email, "", "family"), []string{"family"}) // a single string
			check(signIn("first-"+mark, email, "", nil), nil)
			check(signIn("first-"+mark, email, "", said), kept)
			check(signIn("first-"+mark, email, "", []string{}), nil)

			// A local user, linked by e-mail.
			local := makeTokenTestUser(t, as, f.tenant, "local@"+mark+".example.com", []string{user.RoleUser})
			resp = signIn("local-"+mark, local.user.Email, "", []string{"bosses", "family"})
			assert.False(t, resp.IsNewUser)
			assert.Equal(t, []string{c.role}, resp.User.Roles, "roles follow their own rule")
			check(resp, kept)

			// An invitation, whose roles are its own.
			email = "invited@" + mark + ".example.com"
			resp = signIn("invited-"+mark, email, invite(email), said)
			assert.True(t, resp.IsNewUser)
			assert.Equal(t, []string{user.RoleUser}, resp.User.Roles)
			check(resp, kept)
		})
	}

	t.Run("google", func(t *testing.T) {
		as.oauthConfig = &OAuthConfig{Enabled: true, AllowSelfServiceAccounts: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}
		google := newSigningIdP(t, as, user.GoogleIssuerURL)
		u := makeTokenTestUser(t, as, f.adminAccount, "g@example.com", []string{user.RoleUser})
		setGroups(t, as, f.adminAccount, u.user.ID, "stale")
		for _, groups := range [][]string{nil, {"family"}, nil} {
			st := newState(f.adminAccount, "")
			var claim any
			if groups != nil {
				claim = groups
			}
			say(google, "google-client", "g-1", u.user.Email, st.Nonce, claim)
			body, _ := json.Marshal(map[string]string{"code": "made-up", "state": st.State})
			rr := send(http.MethodPost, "/api/v1/oauth/google/callback", string(body))
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			assert.Equal(t, groups, storedGroups(t, as, f.adminAccount, u.user.ID))
		}
	})

	t.Run("a refused sign-in changes nothing", func(t *testing.T) {
		setGroups(t, as, f.tenant, f.member.user.ID, "family")
		claims := &OIDCClaims{Subject: "m", Email: f.member.user.Email, EmailVerified: false, Groups: []string{"bosses"}}
		_, _, err := as.syncFederatedUser(conn, claims, f.tenant, nil)
		require.Error(t, err)
		assert.Equal(t, []string{"family"}, storedGroups(t, as, f.tenant, f.member.user.ID))
	})

	t.Run("the groups outlive the connection", func(t *testing.T) {
		off := *conn
		off.Enabled = false
		require.NoError(t, as.Store().PutOIDCConnection(f.tenant, &off))
		assert.Equal(t, []string{"family"}, storedGroups(t, as, f.tenant, f.member.user.ID))
		require.Equal(t, http.StatusOK, f.as_(f.tenantAdmin, f.tenant, http.MethodDelete, "/api/v1/oidc/connection", nil, t).status)
		assert.Equal(t, []string{"family"}, storedGroups(t, as, f.tenant, f.member.user.ID))
	})
}

// TestUsersRoutesAnswerTheGroups: the user's record, the list, /users/me
// (with a session and with an API key) and the login answer them, a user
// without any has no field, and the tokens name none.
func TestUsersRoutesAnswerTheGroups(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	want := []string{"family", "freedom_admins"}
	setGroups(t, f.as, f.tenant, f.member.user.ID, want...)
	path := "/api/v1/users/" + url.PathEscape(f.member.user.ID)

	var detail struct{ User UserView }
	r := f.as_(f.tenantAdmin, f.tenant, http.MethodGet, path, nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &detail)
	assert.Equal(t, want, detail.User.Groups)

	var list []UserView
	r = f.as_(f.tenantAdmin, f.tenant, http.MethodGet, "/api/v1/users", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &list)
	byID := map[string][]string{}
	for _, u := range list {
		byID[u.ID] = u.Groups
	}
	assert.Equal(t, map[string][]string{f.member.user.ID: want, f.tenantAdmin.user.ID: nil}, byID)
	assert.Equal(t, 1, strings.Count(string(r.body), `"groups"`), "none is no field")

	var me MeResponse
	r = f.as_(f.member, f.tenant, http.MethodGet, "/api/v1/users/me", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &me)
	assert.Equal(t, want, me.User.Groups)

	// The password sign-in answers them and leaves them.
	login := func(u *user.User) (*SessionResponse, *jwt.UserClaims) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/login", nil)
		req.Header.Set("Authorization", basicAuthorization(u.Email, "pw"))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var resp SessionResponse
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
		claims, err := jwt.DecodeUserClaims(resp.Token)
		require.NoError(t, err)
		claims.ID, claims.IssuedAt, claims.Expires = "", 0, 0
		return &resp, claims
	}
	resp, with := login(f.member.user)
	assert.Equal(t, want, resp.User.Groups)
	assert.Equal(t, want, storedGroups(t, f.as, f.tenant, f.member.user.ID), "a password sign-in leaves them")
	setGroups(t, f.as, f.tenant, f.member.user.ID)
	resp, without := login(f.member.user)
	assert.Nil(t, resp.User.Groups)
	assert.Equal(t, without, with, "the token's claims are the same with groups and without")

	// Another write of the record, and one read by e-mail or key.
	setGroups(t, f.as, f.tenant, f.member.user.ID, want...)
	_, err := st.UpdateUser(f.tenant, f.member.user.ID, func(cur *user.User) error {
		cur.SetRoles([]string{user.RoleViewer})
		return nil
	})
	require.NoError(t, err)
	byMail, _, err := st.GetUserByEmail(f.member.user.Email)
	require.NoError(t, err)
	assert.Equal(t, want, byMail.Groups)
	byKey, err := st.GetUserByPublicKey(f.tenant, f.member.user.PublicKey)
	require.NoError(t, err)
	assert.Equal(t, want, byKey.Groups)
	assert.Equal(t, []string{user.RoleViewer}, byKey.Roles)
}

// TestAPIKeyLeavesTheGroups: a request with a user's API key answers the
// holder's groups and changes none.
func TestAPIKeyLeavesTheGroups(t *testing.T) {
	f := newKeyFixture(t)
	setGroups(t, f.as, f.tenant, f.member.user.ID, "family")
	key := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"mine"}`)
	rr := f.do(key.Key, "", http.MethodGet, "/api/v1/users/me", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var me MeResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &me))
	assert.Equal(t, []string{"family"}, me.User.Groups)
	assert.Equal(t, []string{"family"}, storedGroups(t, f.as, f.tenant, f.member.user.ID))
}

// TestNoRouteSetsTheGroups sends a body that names groups to every route
// that writes a user, and finds the user's groups as they were. A new
// writing route under /users has to be added here.
func TestNoRouteSetsTheGroups(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	member := f.member.user
	const users = "/api/v1/users"
	withGroups := func(more map[string]any) []byte {
		body := map[string]any{"groups": []string{"bosses"}, "Groups": []string{"bosses"}, "user": map[string]any{"groups": []string{"bosses"}}}
		for k, v := range more {
			body[k] = v
		}
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		return raw
	}
	var photo bytes.Buffer
	form := multipart.NewWriter(&photo)
	require.NoError(t, form.WriteField("groups", "bosses"))
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="photo"; filename="p.png"`}, "Content-Type": {"image/png"},
	})
	require.NoError(t, err)
	require.NoError(t, png.Encode(part, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	require.NoError(t, form.Close())

	cases := map[string]struct {
		body        []byte
		contentType string
		as          *user.User
		basic       bool
		status      int
	}{
		"POST " + users + "/me/photo":                 {body: photo.Bytes(), contentType: form.FormDataContentType(), as: member, status: http.StatusOK},
		"DELETE " + users + "/me/photo":               {body: withGroups(nil), as: member, status: http.StatusNoContent},
		"PUT " + users + "/me/theme":                  {body: withGroups(map[string]any{"theme_preference": "dark"}), as: member, status: http.StatusOK},
		"PUT " + users + "/me/preferences/{key}":      {body: withGroups(map[string]any{"value": "bosses"}), as: member, status: http.StatusOK},
		"DELETE " + users + "/me/preferences/{key}":   {body: withGroups(nil), as: member, status: http.StatusOK},
		"PUT " + users + "/me/password":               {body: withGroups(map[string]any{"current_password": "pw", "new_password": "new-password"}), as: member, status: http.StatusOK},
		"POST " + users + "/me/credentials":           {body: withGroups(nil), as: member, status: http.StatusOK},
		"POST " + users + "/me/revoke-sessions":       {body: withGroups(nil), as: member, status: http.StatusOK},
		"POST " + users + "/{userID}/revoke-sessions": {body: withGroups(nil), as: f.tenantAdmin.user, status: http.StatusOK},
		"POST " + users + "/{userID}/token":           {body: withGroups(nil), as: member, basic: true, status: http.StatusCreated},
		// They keep records of their own, never the user's.
		"POST " + users + "/me/totp":                              {body: withGroups(map[string]any{"password": "pw"}), as: member, status: http.StatusCreated},
		"POST " + users + "/me/totp/confirm":                      {body: withGroups(map[string]any{"code": "x"}), as: member, status: http.StatusBadRequest},
		"POST " + users + "/me/totp/remove":                       {body: withGroups(map[string]any{"code": "x"}), as: member, status: http.StatusNotFound},
		"POST " + users + "/me/step-up":                           {body: withGroups(map[string]any{"code": "x"}), as: member, status: http.StatusNotFound},
		"DELETE " + users + "/{id}/totp":                          {body: withGroups(nil), as: f.tenantAdmin.user, status: http.StatusNoContent},
		"POST /api/v1/accounts/{accountID}/users/{userID}/unlock": {body: withGroups(nil), as: f.tenantAdmin.user, status: http.StatusOK},
	}
	// One makes a user, which is tested below, and one removes it.
	elsewhere := map[string]bool{"POST " + users: true, "DELETE " + users + "/{userID}": true}

	require.NoError(t, f.as.Router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || (tpl != users && !strings.HasPrefix(tpl, users+"/")) {
			return nil
		}
		methods, err := route.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			_, here := cases[m+" "+tpl]
			assert.True(t, m == http.MethodGet || here || elsewhere[m+" "+tpl], "%s %s writes a user and is not in this test", m, tpl)
		}
		return nil
	}))

	// fresh undoes what one case leaves for the next, which come in any
	// order: a changed password and a two-factor enrolment.
	fresh := func(t *testing.T) {
		t.Helper()
		require.NoError(t, st.PutUserPassword(f.tenant, &user.UserPassword{ID: member.ID, HashCost: user.PasswordHashCost, PasswordHash: user.PasswordHashAndSalt("pw", user.PasswordHashCost)}))
		require.NoError(t, st.deleteTOTP(f.tenant, member.ID))
	}
	kp, err := st.GetAccountKeyPair(f.tenant)
	require.NoError(t, err)
	for _, before := range [][]string{nil, {"family"}} {
		setGroups(t, f.as, f.tenant, member.ID, before...)
		for name, c := range cases {
			if c.basic {
				continue
			}
			t.Run(name, func(t *testing.T) {
				fresh(t)
				method, path, _ := strings.Cut(name, " ")
				path = strings.NewReplacer("{key}", "groups", "{userID}", url.PathEscape(member.ID), "{id}", url.PathEscape(member.ID), "{accountID}", f.tenant).Replace(path)
				// A token of its own: some of the routes end the sessions.
				token, err := c.as.MintToken(kp, time.Hour)
				require.NoError(t, err)
				r := httptest.NewRequest(method, path, bytes.NewReader(c.body))
				r.Header.Set("X-Blackbox-AccountID", f.tenant)
				r.Header.Set("Authorization", "Bearer "+token)
				if c.contentType != "" {
					r.Header.Set("Content-Type", c.contentType)
				}
				rr := httptest.NewRecorder()
				f.as.Srv.Handler.ServeHTTP(rr, r)
				require.Equal(t, c.status, rr.Code, rr.Body.String())
				assert.Equal(t, before, storedGroups(t, f.as, f.tenant, member.ID))
			})
		}
	}

	t.Run("a token for a password", func(t *testing.T) {
		fresh(t)
		c := cases["POST "+users+"/{userID}/token"]
		r := httptest.NewRequest(http.MethodPost, users+"/"+url.PathEscape(member.ID)+"/token", bytes.NewReader(c.body))
		r.Header.Set("X-Blackbox-AccountID", f.tenant)
		r.Header.Set("Authorization", basicAuthorization(member.Email, "pw"))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		require.Equal(t, c.status, rr.Code, rr.Body.String())
		assert.Equal(t, []string{"family"}, storedGroups(t, f.as, f.tenant, member.ID))
	})

	t.Run("a new user", func(t *testing.T) {
		body := json.RawMessage(withGroups(map[string]any{"email": "made@tenant.example.com", "password": "password-1", "roles": []string{user.RoleUser}}))
		r := f.as_(f.tenantAdmin, f.tenant, http.MethodPost, users, body, t)
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		assert.NotContains(t, string(r.body), "bosses")
		assert.Nil(t, storedGroups(t, f.as, f.tenant, f.tenant+":made@tenant.example.com"))
	})

	t.Run("an invitation redeemed with a password", func(t *testing.T) {
		inv, err := user.NewInvitation(&user.InvitationConfig{Email: "invited@tenant.example.com", Roles: []string{user.RoleUser}}, f.tenant, "inviter")
		require.NoError(t, err)
		require.NoError(t, st.PutInvitation(inv))
		body := json.RawMessage(withGroups(map[string]any{"token": inv.Token, "password": "password-1"}))
		r := f.do(t, "", "", http.MethodPost, "/api/v1/invitations/redeem", body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		assert.NotContains(t, string(r.body), "bosses")
		assert.Nil(t, storedGroups(t, f.as, f.tenant, f.tenant+":invited@tenant.example.com"))
	})
}
