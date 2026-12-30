package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
)

// realHub is an admin server in process behind an HTTPS front, and a NATS
// server in operator mode that trusts it and asks for client certificates.
// The admin serves its API on both, as a hub does: the other tests of this
// package use a stand-in for it (fakeAdmin).
type realHub struct {
	as      *admin.AdminServer
	account string
	caFile  string
	url     string
	nats    string
	// away is set while a proxy answers 503 for the admin over HTTPS.
	away atomic.Bool
}

func newRealHub(t *testing.T) *realHub {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	ca, err := pki.NewCA("test-root", "test")
	must(err)
	intCert, intKey, err := ca.NewIntermediateX509Certificate("test-intermediate", []string{"test-intermediate"}, nil)
	must(err)
	intKeyDER, err := x509.MarshalPKCS8PrivateKey(intKey)
	must(err)
	h := &realHub{caFile: filepath.Join(dir, "ca.pem")}
	certFile, keyFile := filepath.Join(dir, "int.pem"), filepath.Join(dir, "int.key")
	must(pki.WritePEMToFile(ca.Certificate.Raw, "CERTIFICATE", h.caFile, 0o600))
	must(pki.WriteCertAndKeyToFiles(intCert.Raw, intKeyDER, certFile, keyFile))
	intermediate := &pki.Intermediate{CA: ca.Certificate, Certificate: intCert, PrivateKey: intKey, Org: "test"}
	names, ips := []string{"localhost"}, []string{"127.0.0.1"}
	serverPair, err := intermediate.NewTLSCertificate("localhost", names, ips)
	must(err)
	serverPair.Certificate = append(serverPair.Certificate, intCert.Raw)
	certPEM, keyPEM, err := intermediate.NewCertificate("localhost", names, ips)
	must(err)
	intPEM, err := pki.ParseCertificateX509ToPEM(intCert)
	must(err)
	certPEM = append(append(certPEM, '\n'), intPEM...)
	rootPEM, err := pki.ParseCertificateX509ToPEM(ca.Certificate)
	must(err)

	h.as, err = admin.NewAdminServer(&server.ServerOptions{
		Application: "unit_testing",
		Component:   "admin_server",
		PrivateKey:  keyPEM,
		Certificate: certPEM,
		CA:          rootPEM,
		Metadata: map[string]interface{}{
			"storeLocation":          filepath.Join(dir, "admin.db"),
			"tokenValidMinutes":      60,
			"accountServerURL":       "https://localhost:0",
			"operatorServiceURL":     "https://localhost:0",
			"defaultAdminEmail":      "admin@example.com",
			"defaultAdminPassword":   "not-a-real-password",
			"intermediate_ca_file":   h.caFile,
			"intermediate_cert_file": certFile,
			"intermediate_key_file":  keyFile,
		},
	})
	must(err)
	t.Cleanup(h.as.Close)
	h.as.AddHandlers()
	h.account = h.as.AdminAccountID()

	resolver := httptest.NewServer(h.as.Srv.Handler)
	t.Cleanup(resolver.Close)
	operatorJWT, err := h.as.GetOperatorJWT()
	must(err)
	op, err := jwt.DecodeOperatorClaims(operatorJWT)
	must(err)
	sys, err := h.as.GetSysAccountID()
	must(err)
	accounts, err := natsd.NewURLAccResolver(resolver.URL + "/jwt/v1/accounts/")
	must(err)
	roots := x509.NewCertPool()
	roots.AddCert(ca.Certificate)
	hub, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true, TLS: true, TLSTimeout: 5,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS12,
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots},
		TrustedOperators: []*jwt.OperatorClaims{op}, SystemAccount: sys, AccountResolver: accounts,
	})
	must(err)
	go hub.Start()
	if !hub.ReadyForConnections(5 * time.Second) {
		t.Fatal("the NATS server did not start")
	}
	t.Cleanup(hub.Shutdown)
	h.nats = fmt.Sprintf("tls://localhost:%d", hub.Addr().(*net.TCPAddr).Port)

	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.away.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		h.as.Srv.Handler.ServeHTTP(w, r)
	}))
	front.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS12}
	front.StartTLS()
	t.Cleanup(front.Close)
	h.url = fmt.Sprintf("https://localhost:%d", front.Listener.Addr().(*net.TCPAddr).Port)

	must(h.as.StartNATSAPI(admin.NATSAPIOptions{}))
	collectors, err := h.as.StartCollectors(admin.CollectorOptions{Application: "unit_testing", ControllerURL: h.nats,
		PrivateKey: keyPEM, Certificate: certPEM, CA: rootPEM})
	must(err)
	t.Cleanup(collectors.Close)
	return h
}

// apply applies the managed agent "runner" with a section.
func (h *realHub) apply(t *testing.T, kind, section string) admin.ManagedAgentState {
	t.Helper()
	st, err := h.as.ApplyManagedAgent(admin.ManagedAgent{AccountID: h.account, Name: "runner", ManagedBy: "test runner", Kind: kind,
		Config: json.RawMessage(section), Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}}})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (h *realHub) state(t *testing.T) admin.ManagedAgentState {
	t.Helper()
	states, err := h.as.ManagedAgentStates()
	if err != nil || len(states) != 1 {
		t.Fatalf("%d managed agents, %v", len(states), err)
	}
	return states[0]
}

// pairingToken mints a token for the runner as the console does.
func (h *realHub) pairingToken(t *testing.T) string {
	t.Helper()
	bearer, err := h.as.UserToken(h.account, h.account+":admin@example.com", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/pairing-tokens", bytes.NewReader([]byte(`{"agent":"runner"}`)))
	r.Header.Set("Authorization", "Bearer "+bearer)
	r.Header.Set("X-Blackbox-AccountID", h.account)
	w := httptest.NewRecorder()
	h.as.Srv.Handler.ServeHTTP(w, r)
	var token admin.PairingToken
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &token) != nil {
		t.Fatalf("pairing token: %d", w.Code)
	}
	return token.Token
}

// serviceAccount is a SignInVerifier that knows one credential, once it was
// asked notReady times.
type serviceAccount struct {
	credential, account, name string
	notReady                  int32
	asked                     atomic.Int32
}

func (s *serviceAccount) VerifySignIn(_ context.Context, _, credential string) (string, string, error) {
	if s.asked.Add(1) <= s.notReady {
		return "", "", fmt.Errorf("the agents are not read yet: %w", admin.ErrSignInUnavailable)
	}
	if credential != s.credential {
		return "", "", errors.New("unknown credential")
	}
	return s.account, s.name, nil
}

// TestTheAgentAndTheAdminAgreeOnTheSection joins the two halves: a real
// agent reads its section from a real admin server, keeps the copy, and
// says what it runs; the admin's state shows it with the version and
// generation it stored. A changed section reaches the Live product while
// its Run goes on, and the report follows. A pod signs in again on the
// notice of the change, with a new certificate each time; its first
// sign-ins come before the hub's verifier can judge one.
func TestTheAgentAndTheAdminAgreeOnTheSection(t *testing.T) {
	for name, c := range map[string]struct {
		kind, transport string
		endpoints       func(h *realHub) map[string]string
	}{
		"a paired host over HTTPS": {admin.AgentKindHost, user.TransportHTTPS, func(h *realHub) map[string]string {
			return map[string]string{admin.EndpointAgentHTTPS: h.url}
		}},
		"a paired host over NATS": {admin.AgentKindHost, user.TransportNATS, func(h *realHub) map[string]string {
			return map[string]string{"controller_service": h.nats, "admin_service": h.url}
		}},
		"a pod over NATS": {admin.AgentKindKubernetes, user.TransportNATS, func(h *realHub) map[string]string {
			return map[string]string{"controller_service": h.nats, "admin_service": h.url}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRealHub(t)
			endpoints := map[string]admin.ServiceEndpoint{}
			for kind, url := range c.endpoints(h) {
				endpoints[kind] = admin.ServiceEndpoint{Kind: kind, URL: url}
			}
			if err := h.as.PutServiceEndpointsMap(endpoints); err != nil {
				t.Fatal(err)
			}
			// The admin's encoder escapes these on the way; the version is of
			// the bytes it stored.
			first := h.apply(t, c.kind, "{\"prompt\":\"a < b && c > d\u2028\",\"n\":1}")
			if first.ConfigGeneration != 1 || first.Report != nil || !first.FirstReportAt.IsZero() {
				t.Fatalf("before the agent: generation %d, reported %v", first.ConfigGeneration, first.Report != nil)
			}

			dir := t.TempDir()
			args := []string{"--config-dir", dir, "--ca-file", h.caFile, "run"}
			if c.kind == admin.AgentKindKubernetes {
				h.as.SetSignInVerifier(&serviceAccount{credential: "projected-token", account: h.account, name: "runner", notReady: 2})
				tokenFile := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(tokenFile, []byte("projected-token"), 0o600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--signin", SignInKubernetes, "--admin-url", h.url, "--token-file", tokenFile)
			} else if res := execAgent(t, context.Background(), nil, "--config-dir", dir, "--ca-file", h.caFile, "pair", h.pairingToken(t)); res.err != nil {
				t.Fatal(res.err)
			}

			rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
				sec := Section{Config: env.Config, Version: env.Version, Generation: env.Generation}
				for {
					var in struct {
						Prompt string `json:"prompt"`
						N      int    `json:"n"`
					}
					if err := json.Unmarshal(sec.Config, &in); err != nil || in.Prompt != "a < b && c > d\u2028" {
						t.Errorf("the product was given another prompt: %v", err)
					}
					env.Applied(sec.Version, sec.Generation)
					env.Report(map[string]int{"n": in.N})
					select {
					case <-ctx.Done():
						return nil
					case sec = <-env.Sections():
					}
				}
			})
			lines := &logLines{}
			startAgent(t, func(a *app) {
				a.opts.Run = neverTwice(t, rec.run)
				a.opts.Live = true
				a.opts.RunOffline = true
				a.opts.Version = "v1.2.3"
				a.configPoll = 100 * time.Millisecond
				a.statusEvery = 500 * time.Millisecond
				a.statusGap = 50 * time.Millisecond
				a.l.AttachHook(lines)
			}, args...)

			reported := func(want admin.ManagedAgentState, product string) admin.ManagedAgentState {
				t.Helper()
				var st admin.ManagedAgentState
				// A report whose answer went with the connection, at the
				// reconnect after a renewal, is waited for as long as a
				// report may take before the next one is sent.
				eventuallyWithin(t, statusTimeout+10*time.Second, "report of generation "+fmt.Sprint(want.ConfigGeneration), func() bool {
					st = h.state(t)
					return st.Report != nil && st.Report.Version == want.ConfigVersion &&
						st.Report.Generation == want.ConfigGeneration && string(st.Report.Product) == product
				})
				if st.ConfigVersion != want.ConfigVersion || st.ConfigGeneration != want.ConfigGeneration {
					t.Fatalf("the state is of generation %d", st.ConfigGeneration)
				}
				if st.Report.Source != admin.AgentReportSourceHub || st.Report.AgentVersion != "v1.2.3" || st.Report.Transport != c.transport {
					t.Fatalf("report from %q, agent %q over %q", st.Report.Source, st.Report.AgentVersion, st.Report.Transport)
				}
				if st.FirstReportAt.IsZero() || st.FirstReportAt.After(st.Report.ReportedAt) || st.LastSeen.Before(st.FirstReportAt) {
					t.Fatalf("first report %s, last %s, seen %s", st.FirstReportAt, st.Report.ReportedAt, st.LastSeen)
				}
				if c := readCopyFile(filepath.Join(dir, SectionFileName)); c.Version != want.ConfigVersion || c.Generation != want.ConfigGeneration ||
					sectionHash(c.Config) != want.ConfigVersion {
					t.Fatalf("the copy is of generation %d", c.Generation)
				}
				return st
			}
			began := reported(first, `{"n":1}`)

			second := h.apply(t, c.kind, "{\"prompt\":\"a < b && c > d\u2028\",\"n\":2}")
			if second.ConfigGeneration != 2 || second.ConfigVersion == first.ConfigVersion {
				t.Fatalf("the change is generation %d", second.ConfigGeneration)
			}
			after := reported(second, `{"n":2}`)
			if !after.FirstReportAt.Equal(began.FirstReportAt) {
				t.Fatal("the time of the first report moved")
			}
			// The renewal that the notice asks for has come and gone.
			if c.transport == user.TransportNATS {
				eventually(t, "renewed on the notice", func() bool { return lines.count("JWT renewed") > 0 })
			}
			time.Sleep(time.Second)
			reported(second, `{"n":2}`)
			if rec.calls() != 1 || rec.endedCount() != 0 {
				t.Fatalf("the Live product was called %d times and ended %d times for one change", rec.calls(), rec.endedCount())
			}
		})
	}
}

// TestAnAgentDeletedWhileTheHubWasAwayStopsItsOfflineRun: what the real
// admin answers a deleted agent ends the run from the copy and removes it.
func TestAnAgentDeletedWhileTheHubWasAwayStopsItsOfflineRun(t *testing.T) {
	h := newRealHub(t)
	if err := h.as.PutServiceEndpointsMap(map[string]admin.ServiceEndpoint{
		admin.EndpointAgentHTTPS: {Kind: admin.EndpointAgentHTTPS, URL: h.url}}); err != nil {
		t.Fatal(err)
	}
	applied := h.apply(t, admin.AgentKindHost, `{"n":1}`)
	dir := t.TempDir()
	if res := execAgent(t, context.Background(), nil, "--config-dir", dir, "--ca-file", h.caFile, "pair", h.pairingToken(t)); res.err != nil {
		t.Fatal(res.err)
	}
	rec := newProductRecorder(blockUntilDone)
	startAgent(t, func(a *app) {
		a.opts.Run = neverTwice(t, rec.run)
		a.opts.RunOffline = true
		a.offlineAfter = 200 * time.Millisecond
		a.runRetry = 100 * time.Millisecond
	}, "--config-dir", dir, "--ca-file", h.caFile, "run")
	section := filepath.Join(dir, SectionFileName)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 1 })
	if rec.env(0).Offline {
		t.Fatal("the first call is offline, from the copy of the read that ends the wait")
	}
	if c := readCopyFile(section); c.PublicKey != applied.PublicKey {
		t.Fatalf("the copy names %q", c.PublicKey)
	}
	h.away.Store(true)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 2 })
	if !rec.env(1).Offline {
		t.Fatal("the second call is not offline")
	}
	if err := h.as.DeleteManagedAgent(h.account, "runner"); err != nil {
		t.Fatal(err)
	}
	h.away.Store(false)
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 2 })
	eventually(t, "copy removed", func() bool { return !exists(section) })
	time.Sleep(600 * time.Millisecond)
	if rec.calls() != 2 {
		t.Fatalf("%d calls", rec.calls())
	}
}
