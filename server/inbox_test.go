package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// operatorHub is an operator-mode NATS server over TLS with two accounts.
type operatorHub struct {
	t             *testing.T
	srv           *natsd.Server
	url           string
	key, cert     []byte
	main, tenant  nkeys.KeyPair
	mainID, tenID string
}

func startOperatorHub(t *testing.T) *operatorHub {
	t.Helper()
	h := &operatorHub{t: t}
	h.key, h.cert = testCert(t)
	pair, err := tls.X509KeyPair(h.cert, h.key)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := nkeys.CreateOperator()
	if err != nil {
		t.Fatal(err)
	}
	operatorID, _ := operator.PublicKey()
	resolver := &natsd.MemAccResolver{}
	account := func() (nkeys.KeyPair, string) {
		kp, err := nkeys.CreateAccount()
		if err != nil {
			t.Fatal(err)
		}
		id, _ := kp.PublicKey()
		token, err := jwt.NewAccountClaims(id).Encode(operator)
		if err != nil {
			t.Fatal(err)
		}
		if err := resolver.Store(id, token); err != nil {
			t.Fatal(err)
		}
		return kp, id
	}
	h.main, h.mainID = account()
	h.tenant, h.tenID = account()
	_, sysID := account()
	h.srv, err = natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TrustedOperators: []*jwt.OperatorClaims{jwt.NewOperatorClaims(operatorID)},
		SystemAccount:    sysID,
		AccountResolver:  resolver,
		TLSConfig:        &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12},
		TLSTimeout:       5,
	})
	if err != nil {
		t.Fatal(err)
	}
	go h.srv.Start()
	if !h.srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(h.srv.Shutdown)
	h.url = strings.Replace(h.srv.ClientURL(), "127.0.0.1", "localhost", 1)
	return h
}

// identity mints a JWT in the account: with file, the one a service's
// downloaded credentials file holds, without permissions otherwise.
func (h *operatorHub) identity(account nkeys.KeyPair, file bool) (publicKey, token, seed string) {
	h.t.Helper()
	kp, err := nkeys.CreateUser()
	if err != nil {
		h.t.Fatal(err)
	}
	publicKey, _ = kp.PublicKey()
	s, _ := kp.Seed()
	claims := jwt.NewUserClaims(publicKey)
	claims.Expires = time.Now().Add(time.Hour).Unix()
	if file {
		p := user.ServiceFilePermissions(nil, publicKey, "reports")
		claims.Permissions.Pub.Allow = p.PublishAllow
		claims.Permissions.Sub.Allow = p.SubscribeAllow
	}
	token, err = claims.Encode(account)
	if err != nil {
		h.t.Fatal(err)
	}
	return publicKey, token, string(s)
}

// connect opens a connection of an identity without permissions.
func (h *operatorHub) connect(account nkeys.KeyPair) *nats.Conn {
	h.t.Helper()
	_, token, seed := h.identity(account, false)
	mc, err := messenger.NewClient(&messenger.ClientOptions{
		Application: "unit_testing", Component: "caller", ControllerURL: h.url,
		PrivateKey: h.key, Certificate: h.cert, CA: h.cert, JWT: token, Seed: seed,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(mc.Close)
	return mc.Client.Conn
}

// service builds a Server as a host in its own process does, on the
// credentials given, with one route that answers one x per MiB of its body.
func (h *operatorHub) service(token, seed, prefix string) *Server {
	h.t.Helper()
	s, err := NewServer(&ServerOptions{
		Application: "unit_testing", Component: "reports",
		PrivateKey: h.key, Certificate: h.cert, CA: h.cert,
		Messenger: true, MessengerServerURL: h.url, MessengerAccountID: h.mainID,
		MessengerJWT: token, MessengerSeed: seed, MessengerInboxPrefix: prefix,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(s.MessengerClient.Close)
	h.t.Cleanup(s.Stop)
	s.Router.HandleFunc("/api/v1/size", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, "body", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, strings.Repeat("x", int(n>>20)))
	}).Methods("POST")
	return s
}

// upload calls the service's route over NATS with a body of 3 MiB, which
// the service pulls into an inbox of its own.
func upload(t *testing.T, nc *nats.Conn) {
	t.Helper()
	req, err := natsapi.NewRequest(context.Background(), "POST", "reports", "/api/v1/size", bytes.NewReader(make([]byte, 3<<20)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := natsapi.NewClient(nc).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "xxx" {
		t.Fatalf("upload: %d %q", resp.StatusCode, body)
	}
}

// TestAServiceOnACredentialsFileHearsItsReplies: a server whose JWT hears
// its own inbox alone asks for replies there without being told, gets the
// answers to its requests and its natsapi calls, and pulls the body of a
// request it serves.
func TestAServiceOnACredentialsFileHearsItsReplies(t *testing.T) {
	h := startOperatorHub(t)
	peer := h.connect(h.main)
	if _, err := peer.Subscribe("api.echo.GET.ping", func(m *nats.Msg) { _ = m.Respond([]byte("pong")) }); err != nil {
		t.Fatal(err)
	}
	if err := peer.Flush(); err != nil {
		t.Fatal(err)
	}
	pk, token, seed := h.identity(h.main, true)

	ask := func(s *Server, wait time.Duration) error {
		_, err := s.MessengerClient.Client.Conn.Request("api.echo.GET.ping", nil, wait)
		return err
	}
	derived := h.service(token, seed, "")
	if got := derived.MessengerClient.Client.Conn.Opts.InboxPrefix; got != user.AgentInboxPrefix(pk) {
		t.Fatalf("inbox prefix %q, want the identity's own", got)
	}
	if err := ask(derived, 5*time.Second); err != nil {
		t.Errorf("derived prefix: %v", err)
	}
	named := h.service(token, seed, user.AgentInboxPrefix(pk))
	if err := ask(named, 5*time.Second); err != nil {
		t.Errorf("the prefix as an option: %v", err)
	}
	// The option wins, and the JWT is what makes the prefix necessary.
	wrong := h.service(token, seed, "_INBOX.elsewhere")
	if got := wrong.MessengerClient.Client.Conn.Opts.InboxPrefix; got != "_INBOX.elsewhere" {
		t.Errorf("inbox prefix %q, want the option's", got)
	}
	if err := ask(wrong, 500*time.Millisecond); err == nil {
		t.Error("a reply arrived outside the identity's own inbox")
	}

	if err := derived.StartNATSAPI(); err != nil {
		t.Fatal(err)
	}
	if err := derived.MessengerClient.Client.Conn.Flush(); err != nil {
		t.Fatal(err)
	}
	upload(t, peer)
	// The service calls an API itself: its own here.
	upload(t, derived.MessengerClient.Client.Conn)
}

// TestFollowedAccountsUseTheirOwnInbox: an account connection of
// FollowAccounts asks under the inbox of its own JWT, not under the main
// connection's, and under the server's prefix when its JWT names none.
func TestFollowedAccountsUseTheirOwnInbox(t *testing.T) {
	h := startOperatorHub(t)
	pk, token, seed := h.identity(h.main, true)
	s := h.service(token, seed, user.AgentInboxPrefix(pk))

	tenantPK, tenantToken, tenantSeed := h.identity(h.tenant, true)
	nc, closeFn, err := s.defaultAccountConnector()(h.tenID, tenantToken, tenantSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := nc.Opts.InboxPrefix; got != user.AgentInboxPrefix(tenantPK) {
		t.Errorf("inbox prefix %q, want the account identity's own", got)
	}
	closeFn()
	_, openToken, openSeed := h.identity(h.tenant, false)
	nc, closeFn, err = s.defaultAccountConnector()(h.tenID, openToken, openSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := nc.Opts.InboxPrefix; got != user.AgentInboxPrefix(pk) {
		t.Errorf("inbox prefix %q, want the server's", got)
	}
	closeFn()

	ac, err := s.FollowAccounts(credentials{tenantToken, tenantSeed}, []AccountRef{{ID: h.tenID, Name: "tenant"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close()
	if !has(ac.Accounts(), h.tenID) {
		t.Fatal("the account is not followed")
	}
	// The subscriptions of the account's connection reach the server on
	// their own time.
	caller := h.connect(h.tenant)
	waitFor(t, "the account to be served", func() bool {
		_, err := caller.Request("$SRV.PING.reports", nil, 200*time.Millisecond)
		return err == nil
	})
	upload(t, caller)
}

type credentials struct{ token, seed string }

func (c credentials) ServiceCredentials(string, string) (string, string, error) {
	return c.token, c.seed, nil
}

// TestOwnInboxPrefix: only a JWT whose allow list names its own inbox gives
// a prefix.
func TestOwnInboxPrefix(t *testing.T) {
	account, _ := nkeys.CreateAccount()
	u, _ := nkeys.CreateUser()
	pk, _ := u.PublicKey()
	for _, c := range []struct {
		allow []string
		want  string
	}{
		{nil, ""},
		{[]string{"_INBOX.>", "api.reports.>"}, ""},
		{[]string{"api.reports.>", "_INBOX." + pk + ".>"}, "_INBOX." + pk},
	} {
		claims := jwt.NewUserClaims(pk)
		claims.Permissions.Sub.Allow = c.allow
		token, err := claims.Encode(account)
		if err != nil {
			t.Fatal(err)
		}
		if got := ownInboxPrefix(token); got != c.want {
			t.Errorf("%v: %q, want %q", c.allow, got, c.want)
		}
	}
	for _, token := range []string{"", "not a token"} {
		if got := ownInboxPrefix(token); got != "" {
			t.Errorf("%q: %q", token, got)
		}
	}
}

// TestInboxPrefixIsChecked: NewServer refuses a prefix natsapi and NATS
// would not take, before it connects.
func TestInboxPrefixIsChecked(t *testing.T) {
	for _, prefix := range []string{"_INBOX.", "_INBOX.>", "_INBOX.a b", "replies"} {
		if _, err := NewServer(&ServerOptions{Application: "unit_testing", Component: "x", Messenger: true, MessengerInboxPrefix: prefix}); err == nil {
			t.Errorf("prefix %q was taken", prefix)
		}
	}
}
