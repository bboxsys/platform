package host_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// testLifetime is the agent JWT's lifetime in these tests, in place of the
// admin's HostJWTLifetime.
const testLifetime = 4 * time.Second

// renewFixture is an admin server in process, its account resolver, a NATS
// server in operator mode that trusts it, and an HTTPS front for the admin
// API. The front passes every request to the admin; it records each
// renewal and gives the JWT the admin answered a lifetime of testLifetime
// (the same agent, key and permissions, signed with the account's key).
type renewFixture struct {
	t       *testing.T
	as      *admin.AdminServer
	hub     *natsd.Server
	roots   *x509.CertPool
	account string

	mu       sync.Mutex
	renewals []renewal
	// down makes the renewal route answer 503 while it is set.
	down bool
}

// renewal is what one call to the renewal route carried and answered.
type renewal struct {
	bearer bool
	proof  bool
	status int
	jwt    string
}

func newRenewFixture(t *testing.T) *renewFixture {
	t.Helper()
	dir := t.TempDir()
	ca, err := pki.NewCA("test-root", "test")
	if err != nil {
		t.Fatal(err)
	}
	intCert, intKey, err := ca.NewIntermediateX509Certificate("test-intermediate", []string{"test-intermediate"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	intKeyDER, err := x509.MarshalPKCS8PrivateKey(intKey)
	if err != nil {
		t.Fatal(err)
	}
	caFile, certFile, keyFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "int.pem"), filepath.Join(dir, "int.key")
	if err := pki.WritePEMToFile(ca.Certificate.Raw, "CERTIFICATE", caFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pki.WriteCertAndKeyToFiles(intCert.Raw, intKeyDER, certFile, keyFile); err != nil {
		t.Fatal(err)
	}
	intermediate := &pki.Intermediate{CA: ca.Certificate, Certificate: intCert, PrivateKey: intKey, Org: "test"}
	serverPair, err := intermediate.NewTLSCertificate("localhost", []string{"localhost"}, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	serverPair.Certificate = append(serverPair.Certificate, intCert.Raw)
	certPEM, keyPEM, err := intermediate.NewCertificate("localhost", []string{"localhost"}, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	rootPEM, err := pki.ParseCertificateX509ToPEM(ca.Certificate)
	if err != nil {
		t.Fatal(err)
	}

	as, err := admin.NewAdminServer(&server.ServerOptions{
		Application: "unit_testing",
		Component:   "admin_server",
		PrivateKey:  keyPEM,
		Certificate: certPEM,
		CA:          rootPEM,
		Messenger:   false,
		Metadata: map[string]interface{}{
			"storeLocation":          filepath.Join(dir, "admin.db"),
			"tokenValidMinutes":      60,
			"accountServerURL":       "https://localhost:0",
			"operatorServiceURL":     "https://localhost:0",
			"defaultAdminEmail":      "admin@example.com",
			"defaultAdminPassword":   "not-a-real-password",
			"intermediate_ca_file":   caFile,
			"intermediate_cert_file": certFile,
			"intermediate_key_file":  keyFile,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(as.Close)
	as.AddHandlers()
	f := &renewFixture{t: t, as: as, account: as.AdminAccountID()}

	resolver := httptest.NewServer(as.Srv.Handler)
	t.Cleanup(resolver.Close)
	operatorJWT, err := as.GetOperatorJWT()
	if err != nil {
		t.Fatal(err)
	}
	op, err := jwt.DecodeOperatorClaims(operatorJWT)
	if err != nil {
		t.Fatal(err)
	}
	sys, err := as.GetSysAccountID()
	if err != nil {
		t.Fatal(err)
	}
	acc, err := natsd.NewURLAccResolver(resolver.URL + "/jwt/v1/accounts/")
	if err != nil {
		t.Fatal(err)
	}
	f.hub, err = natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		TLS: true, TLSConfig: &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS12}, TLSTimeout: 5,
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: acc,
	})
	if err != nil {
		t.Fatal(err)
	}
	go f.hub.Start()
	if !f.hub.ReadyForConnections(5 * time.Second) {
		t.Fatal("the NATS server did not start")
	}
	t.Cleanup(f.hub.Shutdown)

	front := httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	front.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS12}
	front.StartTLS()
	t.Cleanup(front.Close)

	f.roots = x509.NewCertPool()
	f.roots.AddCert(ca.Certificate)
	if err := as.PutServiceEndpointsMap(map[string]admin.ServiceEndpoint{
		"controller_service": {Kind: "controller_service", URL: fmt.Sprintf("tls://127.0.0.1:%d", f.hub.Addr().(*net.TCPAddr).Port)},
		"admin_service":      {Kind: "admin_service", URL: front.URL},
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// serve passes a request to the admin; a renewal's answer gets a JWT of
// testLifetime.
func (f *renewFixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/agents/renew" {
		f.as.Srv.Handler.ServeHTTP(w, r)
		return
	}
	f.mu.Lock()
	down := f.down
	f.mu.Unlock()
	if down {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var proof admin.RenewProof
	_ = json.Unmarshal(body, &proof)
	r.Body = io.NopCloser(bytes.NewReader(body))
	rec := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rec, r)
	got := renewal{bearer: r.Header.Get("Authorization") != "", proof: proof.PublicKey != "" && proof.Signature != "", status: rec.Code}
	if rec.Code == http.StatusOK {
		var ans admin.RenewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
			f.t.Errorf("renewal answer: %v", err)
		}
		claims, err := jwt.DecodeUserClaims(ans.JWT)
		if err != nil {
			f.t.Errorf("renewed JWT: %v", err)
		}
		ans.JWT, ans.JWTExpiresAt, err = f.mint(claims.Subject)
		if err != nil {
			f.t.Errorf("mint: %v", err)
		}
		got.jwt = ans.JWT
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ans)
	} else {
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}
	f.mu.Lock()
	f.renewals = append(f.renewals, got)
	f.mu.Unlock()
}

// mint signs a JWT of testLifetime for the agent with publicKey, as the
// admin's issueAgentJWT does.
func (f *renewFixture) mint(publicKey string) (string, time.Time, error) {
	a, err := f.as.Store().GetAgentByPublicKey(f.account, publicKey)
	if err != nil {
		return "", time.Time{}, err
	}
	kp, err := f.as.Store().GetAccountKeyPair(f.account)
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(testLifetime).Truncate(time.Second).UTC()
	token, err := a.IssueToken(kp, user.AgentSessionPermissionsFor(a.Permissions, a.PublicKey), expires)
	return token, expires, err
}

func (f *renewFixture) seen() []renewal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]renewal(nil), f.renewals...)
}

// configuration registers a host and answers its configuration as the
// configuration route does, with a JWT of testLifetime.
func (f *renewFixture) configuration(hostID string) *host.AgentConfig {
	t := f.t
	ac, err := f.as.AgentConfiguration(&user.AgentConfigurationOptions{AccountID: f.account, HostID: hostID, Hostname: hostID + ".example.com"})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := jwt.DecodeUserClaims(ac.JWT)
	if err != nil {
		t.Fatal(err)
	}
	ac.JWT, ac.JWTExpiresAt, err = f.mint(claims.Subject)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(ac)
	if err != nil {
		t.Fatal(err)
	}
	var cfg host.AgentConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return &cfg
}

// observer is a connection of another identity of the account that
// receives what the agent publishes on subject.
func (f *renewFixture) observer(subject string) chan *nats.Msg {
	t := f.t
	other, err := f.as.Store().NewAgent(&user.UserConfig{AccountID: f.account, HostID: "observer", Hostname: "observer.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	kp, err := f.as.Store().GetAccountKeyPair(f.account)
	if err != nil {
		t.Fatal(err)
	}
	token, err := other.IssueToken(kp, nil, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	nc, err := nats.Connect(f.hub.ClientURL(), nats.UserJWTAndSeed(token, other.Seed), nats.Secure(&tls.Config{RootCAs: f.roots, ServerName: "localhost", MinVersion: tls.VersionTLS12}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	ch := make(chan *nats.Msg, 64)
	if _, err := nc.ChanSubscribe(subject, ch); err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return ch
}

// watchErrors records the asynchronous errors the server sends the
// agent's connection.
func watchErrors(t *testing.T, a *host.Agent) func() []string {
	t.Helper()
	if a.Messenger == nil || a.Messenger.Client == nil {
		t.Fatal("the agent did not connect")
	}
	var mu sync.Mutex
	var errs []string
	record := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		errs = append(errs, err.Error())
		mu.Unlock()
	}
	nc := a.Messenger.Client.Conn
	nc.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { record(err) })
	nc.SetDisconnectErrHandler(func(_ *nats.Conn, err error) { record(err) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), errs...)
	}
}

func expiredIn(errs []string) bool {
	for _, e := range errs {
		if strings.Contains(strings.ToLower(e), "expired") {
			return true
		}
	}
	return false
}

// ping publishes on the agent's connection and waits for the observer.
func ping(t *testing.T, a *host.Agent, ch chan *nats.Msg, subject string) error {
	t.Helper()
	want := fmt.Sprintf("ping %d", time.Now().UnixNano())
	if err := a.Messenger.Client.Conn.Publish(subject, []byte(want)); err != nil {
		return err
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m := <-ch:
			if string(m.Data) == want {
				return nil
			}
		case <-deadline:
			return fmt.Errorf("the observer did not receive %q", want)
		}
	}
}

// TestAgentRenewsItsJWT: a host.Agent started from a registered
// configuration with jwt_expires_at renews its JWT at the admin server at
// half of its remaining lifetime, each time with its bearer and a proof of
// its seed, and its NATS connection outlives every JWT it was opened with.
func TestAgentRenewsItsJWT(t *testing.T) {
	f := newRenewFixture(t)
	// A subject an agent with no permissions on record may publish
	// (user.MachinePublishSubjects): it has no other of its own.
	const subject = "sys.metrics.renewal.ping"
	ch := f.observer(subject)
	cfg := f.configuration("renewing")
	first := cfg.JWT

	a, err := host.NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	host.SetRenewalTimesForTest(a, 200*time.Millisecond, 200*time.Millisecond)
	a.Start()
	t.Cleanup(a.SignalAndWaitAllClosed)
	errs := watchErrors(t, a)
	if err := ping(t, a, ch, subject); err != nil {
		t.Fatalf("before any renewal: %v", err)
	}

	// Three renewals take about three halves of the lifetime; the connection
	// is then checked once the JWT current before the third has expired.
	deadline := time.Now().Add(6 * testLifetime)
	for len(f.seen()) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d renewals in %s, want 3", len(f.seen()), 6*testLifetime)
		}
		time.Sleep(50 * time.Millisecond)
	}
	third := time.Now()
	time.Sleep(testLifetime)

	seen := f.seen()
	tokens := map[string]bool{first: true}
	for i, r := range seen {
		if r.status != http.StatusOK || !r.bearer || !r.proof {
			t.Fatalf("renewal %d: status %d, bearer %v, proof %v; want 200 with a bearer and a proof", i+1, r.status, r.bearer, r.proof)
		}
		if tokens[r.jwt] {
			t.Fatalf("renewal %d answered a JWT seen before", i+1)
		}
		tokens[r.jwt] = true
	}
	token, expires := a.JWT()
	if token != seen[len(seen)-1].jwt {
		t.Fatal("the agent does not hold the last JWT it was given")
	}
	if a.Messenger.JWT() != token {
		t.Fatal("the connection does not present the last JWT")
	}
	if !expires.After(time.Now()) {
		t.Fatalf("the current JWT expired at %s", expires)
	}
	if st := a.Messenger.Client.Conn.Status(); st != nats.CONNECTED {
		t.Fatalf("connection status %v %s after the third renewal, want CONNECTED", st, time.Since(third))
	}
	if e := errs(); expiredIn(e) {
		t.Fatalf("the server ended a connection for an expired JWT: %q", e)
	}
	if err := ping(t, a, ch, subject); err != nil {
		t.Fatalf("after %d renewals: %v", len(seen), err)
	}
}

// TestAgentWithoutExpiryDoesNotRenew: a configuration without
// jwt_expires_at runs as before: no renewal, and the connection ends when
// its JWT expires.
func TestAgentWithoutExpiryDoesNotRenew(t *testing.T) {
	f := newRenewFixture(t)
	cfg := f.configuration("unrenewed")
	cfg.JWTExpiresAt = time.Time{}

	a, err := host.NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.Start()
	t.Cleanup(a.SignalAndWaitAllClosed)
	errs := watchErrors(t, a)

	deadline := time.Now().Add(testLifetime + 5*time.Second)
	for !expiredIn(errs()) {
		if time.Now().After(deadline) {
			t.Fatalf("no expiry seen in %s: %q", testLifetime+5*time.Second, errs())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(f.seen()); n != 0 {
		t.Fatalf("%d renewals, want none", n)
	}
}

func (f *renewFixture) setDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

// TestAgentReconnectsAfterAnOutagePastExpiry: when the admin cannot
// be reached until well after the JWT has expired, the server's refusals
// of the expired JWT do not close the connection for good: the renewal
// that succeeds afterwards brings it back.
func TestAgentReconnectsAfterAnOutagePastExpiry(t *testing.T) {
	f := newRenewFixture(t)
	// A subject an agent with no permissions on record may publish
	// (user.MachinePublishSubjects): it has no other of its own.
	const subject = "sys.metrics.outage.ping"
	ch := f.observer(subject)
	cfg := f.configuration("outage")
	_, expires := cfg.JWT, cfg.JWTExpiresAt

	a, err := host.NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	host.SetRenewalTimesForTest(a, 200*time.Millisecond, 200*time.Millisecond)
	f.setDown(true)
	a.Start()
	t.Cleanup(a.SignalAndWaitAllClosed)
	errs := watchErrors(t, a)
	if err := ping(t, a, ch, subject); err != nil {
		t.Fatalf("before the outage: %v", err)
	}

	// The JWT expires, and the server refuses it at several reconnects.
	time.Sleep(time.Until(expires) + 5*time.Second)
	if !expiredIn(errs()) {
		t.Fatalf("no expiry seen: %q", errs())
	}
	if a.Messenger.Client.Conn.IsClosed() {
		t.Fatal("the connection closed during the outage")
	}

	f.setDown(false)
	deadline := time.Now().Add(10 * time.Second)
	for a.Messenger.Client.Conn.Status() != nats.CONNECTED {
		if time.Now().After(deadline) {
			t.Fatalf("connection status %v 10s after the admin came back", a.Messenger.Client.Conn.Status())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := ping(t, a, ch, subject); err != nil {
		t.Fatalf("after the outage: %v", err)
	}
}
