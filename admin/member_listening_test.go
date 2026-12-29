package admin

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memberFixture is an operator-mode server with JetStream and, in the ADMIN
// account, a service, an administrator and a member: a user without the
// administrator role, connected with an inbox prefix of its own.
type memberFixture struct {
	service, admin, member *nats.Conn
}

func newMemberFixture(t *testing.T, memberPermissions *user.NATSPermissions) *memberFixture {
	t.Helper()
	f := newVaultFixture(t)
	hub := startOperatorHubWith(t, f.as, func(o *natsd.Options) { o.JetStream, o.StoreDir = true, t.TempDir() })
	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	connect := func(token, seed string, options ...nats.Option) *nats.Conn {
		t.Helper()
		options = append(options, nats.UserJWTAndSeed(token, seed), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		nc, err := nats.Connect(hub.ClientURL(), options...)
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	person := func(email, role string, p *user.NATSPermissions) *nats.Conn {
		t.Helper()
		u, err := f.as.Store().NewUser(&user.UserConfig{Email: email, Password: "pw", Roles: []string{role}, AccountID: f.adminAccount, Permissions: p})
		require.NoError(t, err)
		token, err := u.MintToken(kp, time.Hour)
		require.NoError(t, err)
		return connect(token, u.Seed, nats.CustomInboxPrefix("_INBOX."+u.PublicKey))
	}
	svc, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.adminAccount, Name: "echo"})
	require.NoError(t, err)
	token, err := svc.MintToken(kp, time.Hour)
	require.NoError(t, err)
	return &memberFixture{
		service: connect(token, svc.Seed),
		admin:   person("root2@example.com", user.RoleAdministrator, nil),
		member:  person("member@example.com", user.RoleUser, memberPermissions),
	}
}

// TestAMemberHearsNobodyElse: a member's subscriptions, wildcards included,
// receive neither the replies to another client nor the account's events.
func TestAMemberHearsNobodyElse(t *testing.T) {
	for name, permissions := range map[string]*user.NATSPermissions{
		"no permissions of its own": nil,
		"every inbox allowed":       {SubscribeAllow: []string{"_INBOX.>"}},
		"everything allowed":        {SubscribeAllow: []string{">"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMemberFixture(t, permissions)
			_, err := f.service.Subscribe("echo.secret", func(m *nats.Msg) { _ = m.Respond([]byte("for the administrator alone")) })
			require.NoError(t, err)
			require.NoError(t, f.service.Flush())

			var heard []*nats.Subscription
			for _, s := range []string{">", "_INBOX.>", "*.*.>", f.admin.Opts.InboxPrefix + ".>", "secrets.rotated.>", "events.>"} {
				sub, err := f.member.SubscribeSync(s)
				require.NoError(t, err)
				heard = append(heard, sub)
			}
			require.NoError(t, f.member.Flush())

			reply, err := f.admin.Request("echo.secret", nil, 5*time.Second)
			require.NoError(t, err)
			require.Equal(t, "for the administrator alone", string(reply.Data))
			for _, s := range []string{"events.made", "secrets.rotated.some-secret"} {
				require.NoError(t, f.service.Publish(s, []byte("event")))
			}
			require.NoError(t, f.service.Flush())
			// Whatever the server routes to the member was sent to it by the
			// time it answers this.
			time.Sleep(200 * time.Millisecond)
			require.NoError(t, f.member.Flush())
			for _, sub := range heard {
				for m, err := sub.NextMsg(20 * time.Millisecond); err == nil; m, err = sub.NextMsg(20 * time.Millisecond) {
					t.Errorf("subscription %q heard %q: %q", sub.Subject, m.Subject, m.Data)
				}
			}
		})
	}
}

// TestAMembersFileHearsNobodyElse: with the credentials file a user of the
// role user or viewer downloads, the NATS server refuses a subscription to
// everything, to every inbox, to another identity's inbox, to the API's
// requests, to the account's events and to JetStream's, and takes the one to
// the user's own inbox.
func TestAMembersFileHearsNobodyElse(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHubWith(t, f.as, func(*natsd.Options) {})
	other := makeTokenTestUser(t, f.as, f.adminAccount, "other@example.com", []string{user.RoleAdministrator})
	for _, role := range []string{user.RoleUser, user.RoleViewer} {
		t.Run(role, func(t *testing.T) {
			u := makeTokenTestUser(t, f.as, f.adminAccount, role+"-file@example.com", []string{role})
			r := httptest.NewRequest(http.MethodPost, "/api/v1/users/me/credentials", nil)
			r.Header.Set("X-Blackbox-AccountID", f.adminAccount)
			r.Header.Set("Authorization", "Bearer "+identityBearer(t, f.as, f.adminAccount, u.user.UserBase))
			rr := httptest.NewRecorder()
			f.as.Srv.Handler.ServeHTTP(rr, r)
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			token, err := jwt.ParseDecoratedJWT(rr.Body.Bytes())
			require.NoError(t, err)

			refused := make(chan error, 16)
			nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(token, u.user.Seed),
				nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refused <- err }))
			require.NoError(t, err)
			t.Cleanup(nc.Close)
			for _, s := range []string{
				">", "_INBOX.>", "_INBOX." + other.user.PublicKey + ".>", "api.>", "api.admin_service.GET.users",
				"events.>", "secrets.rotated.>", "agents.config.*", "kg.changed.*", "sys.>", "$JS.EVENT.>", "$SRV.>",
			} {
				_, err := nc.SubscribeSync(s)
				require.NoError(t, err)
				select {
				case err := <-refused:
					assert.ErrorIs(t, err, nats.ErrPermissionViolation, s)
					assert.ErrorContains(t, err, `"`+s+`"`)
				case <-time.After(5 * time.Second):
					t.Errorf("a subscription to %q is not refused", s)
				}
			}

			own, err := nc.SubscribeSync("_INBOX." + u.user.PublicKey + ".x")
			require.NoError(t, err)
			require.NoError(t, nc.Publish(own.Subject, []byte("mine")))
			m, err := own.NextMsg(5 * time.Second)
			require.NoError(t, err)
			assert.Equal(t, "mine", string(m.Data))
			assert.Empty(t, refused)
		})
	}
}

// TestAMemberReadsNoStream: what a member may not hear as it is sent, it
// cannot have read back to its own inbox out of JetStream either.
func TestAMemberReadsNoStream(t *testing.T) {
	f := newMemberFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	js, err := jetstream.New(f.service)
	require.NoError(t, err)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "WORK", Subjects: []string{"work.>"}, AllowDirect: true})
	require.NoError(t, err)
	_, err = js.Publish(ctx, "work.one", []byte("stored for a service"))
	require.NoError(t, err)

	read := func(nc *nats.Conn) map[string]string {
		got := map[string]string{}
		for _, r := range []struct{ subject, body string }{
			{"$JS.API.STREAM.MSG.GET.WORK", `{"seq":1}`},
			{"$JS.API.DIRECT.GET.WORK", `{"seq":1}`},
			{"$JS.API.STREAM.NAMES", ``},
		} {
			if m, err := nc.Request(r.subject, []byte(r.body), 500*time.Millisecond); err == nil {
				got[r.subject] = string(m.Data)
			}
		}
		inbox, err := nc.SubscribeSync(nats.NewInbox())
		if nc.Opts.InboxPrefix != "" {
			inbox, err = nc.SubscribeSync(nc.NewInbox())
		}
		require.NoError(t, err)
		body := `{"stream_name":"WORK","config":{"deliver_subject":"` + inbox.Subject + `","ack_policy":"none","deliver_policy":"all"}}`
		_, _ = nc.Request("$JS.API.CONSUMER.CREATE.WORK", []byte(body), 500*time.Millisecond)
		if m, err := inbox.NextMsg(500 * time.Millisecond); err == nil {
			got["a push consumer"] = string(m.Data)
		}
		return got
	}
	assert.Len(t, read(f.admin), 4, "an administrator reads the stream each way, so the member's reads are the right ones")
	assert.Empty(t, read(f.member))
}

// TestAMemberCallsTheAPI: a member's own calls work with the inbox prefix
// it is given, a body that goes in several messages included.
func TestAMemberCallsTheAPI(t *testing.T) {
	f := newMemberFixture(t, nil)
	router := http.NewServeMux()
	router.HandleFunc("POST /api/v1/echo", func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(w, r.Body) })
	s, err := natsapi.New(natsapi.Options{Service: "echo_service", Handler: router, Logger: logger.NewLogger("test", "echo")})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	require.NoError(t, s.Serve("account", f.service))
	require.NoError(t, f.service.Flush())

	body := bytes.Repeat([]byte("0123456789abcdef"), 3<<16) // 3 MiB
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := natsapi.NewRequest(ctx, http.MethodPost, "echo_service", "/api/v1/echo", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer made-up")
	resp, err := natsapi.NewClient(f.member).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, bytes.Equal(body, got), "the body came back whole (%d bytes)", len(got))
}

// TestADemotedAdministratorsSessionsEnd: an administrator's JWT hears the
// whole account, so a sign-in whose groups take the role away ends the ones
// issued before it, and one that leaves the roles as they are ends none.
func TestADemotedAdministratorsSessionsEnd(t *testing.T) {
	f := newVaultFixture(t)
	made := makeTokenTestUser(t, f.as, f.adminAccount, "pat@example.com", []string{user.RoleAdministrator})
	conn := &user.OIDCConnection{
		Slug: "idp", AccountID: f.adminAccount, IssuerURL: "https://idp.example.com",
		GroupRoleMappings: map[string]string{"admins": user.RoleAdministrator, "family": user.RoleUser},
	}
	signIn := func(group string) (*user.User, bool) {
		t.Helper()
		u, _, err := f.as.syncFederatedUser(conn, &OIDCClaims{Subject: "pat", Email: "pat@example.com", EmailVerified: true, Groups: []string{group}}, f.adminAccount, nil)
		require.NoError(t, err)
		account, err := f.as.Store().GetAccountByID(f.adminAccount)
		require.NoError(t, err)
		claims, err := jwt.DecodeAccountClaims(account.Token)
		require.NoError(t, err)
		_, revoked := claims.Revocations[made.user.PublicKey]
		assert.Equal(t, revoked, u.TokensValidAfter != 0, "the API and NATS agree")
		return u, revoked
	}
	_, revoked := signIn("admins")
	assert.False(t, revoked, "the first sign-in, matched by address, keeps the role")
	_, revoked = signIn("admins")
	assert.False(t, revoked, "a later one, by its identity, keeps it too")

	u, revoked := signIn("family")
	assert.Equal(t, []string{user.RoleUser}, u.Roles)
	assert.True(t, revoked, "the role is gone, and the sessions it had")

	kp, err := f.as.Store().GetAccountKeyPair(f.adminAccount)
	require.NoError(t, err)
	token, err := u.MintToken(kp, time.Hour)
	require.NoError(t, err)
	fresh, err := jwt.DecodeUserClaims(token)
	require.NoError(t, err)
	account, err := f.as.Store().GetAccountByID(f.adminAccount)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	assert.False(t, claims.IsClaimRevoked(fresh), "the session of this sign-in stands")
	assert.Equal(t, jwt.StringList{"_INBOX." + u.PublicKey + ".>"}, fresh.Permissions.Sub.Allow)
}
