package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// testPKI is a CA and a certificate it signed for localhost and 127.0.0.1.
type testPKI struct {
	caPEM, certPEM, keyPEM []byte
	caFile                 string
	pair                   tls.Certificate
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "agent test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	p := &testPKI{
		caPEM:   pemBlock("CERTIFICATE", caDER),
		certPEM: pemBlock("CERTIFICATE", der),
		keyPEM:  pemBlock("EC PRIVATE KEY", keyDER),
	}
	p.pair, err = tls.X509KeyPair(p.certPEM, p.keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	p.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p.caFile, p.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func pemBlock(kind string, der []byte) []byte {
	var b bytes.Buffer
	b.WriteString("-----BEGIN " + kind + "-----\n")
	enc := base64.StdEncoding.EncodeToString(der)
	for len(enc) > 64 {
		b.WriteString(enc[:64] + "\n")
		enc = enc[64:]
	}
	b.WriteString(enc + "\n-----END " + kind + "-----\n")
	return b.Bytes()
}

func (p *testPKI) serverTLS() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{p.pair}, MinVersion: tls.VersionTLS12}
}

func (p *testPKI) clientTLS() *tls.Config {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.caPEM)
	return &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12}
}

// call is one request the fake admin served.
type call struct {
	method, path, bearer, transport string
}

// fakeAdmin is the admin server's side of the contract: pairing, sign-in,
// renewal and the granted secrets, served over HTTPS and over NATS.
type fakeAdmin struct {
	t   *testing.T
	pki *testPKI

	accountKP nkeys.KeyPair
	accountID string
	userKP    nkeys.KeyPair
	publicKey string
	seed      string
	lifetime  time.Duration

	https *httptest.Server
	nats  *natsd.Server

	mu        sync.Mutex
	calls     []call
	issued    map[string]bool // JWTs this admin issued
	pairToken string
	// pairHostname is the name the last host that paired gave.
	pairHostname string
	credential   string // the ServiceAccount token it accepts
	signIns      int
	renewals     int
	proofs       int
	// bearerProofs counts renewals by bearer that carried a valid proof;
	// requireProof refuses one without, and a proof seen before, as the
	// admin does from v0.40.0.
	bearerProofs int
	requireProof bool
	seenProofs   map[string]bool
	transports   []user.Transport
	vault        map[string]*secrets.Secret
	// config is the product section GET agents/me/config answers;
	// configFailures is how many reads of it answer 500 first.
	config         json.RawMessage
	configFailures int
	// generation is the section's, counted by setConfig.
	generation int64
	// publish is the publish allow list of the JWTs it issues, nil for
	// none. saysAccess is an admin that answers the version of that access
	// with the section, false one from before; otherAccess is answered in
	// the place of it.
	publish     []string
	saysAccess  bool
	otherAccess string
	// proxy is what a proxy in front of the admin answers for it over
	// HTTPS while the admin is down; 0 is an admin that is up.
	proxy int
	// renewCode is what a renewal is answered instead of a JWT, 0 for one.
	renewCode int
	// signInCode is what a sign-in is answered, 0 for the usual.
	signInCode int
	// statusCode is the answer of POST agents/me/status; 0 is an admin
	// from before the route, 404. reports are the bodies it took with a
	// 204, reportsAt when.
	statusCode int
	reports    []reportBody
	// audiences are the services it makes tokens for; without any it
	// answers 404, as an admin whose services are one process does.
	audiences []string
	// exchangeCode is what an exchange is answered instead, 0 for the usual.
	exchangeCode int
	reportsAt    []time.Time
}

// reportBody is a body of POST agents/me/status, as raw keys.
type reportBody map[string]json.RawMessage

// section is "version generation source" of a report.
func (b reportBody) section() string {
	var version, source string
	json.Unmarshal(b["version"], &version)
	json.Unmarshal(b["source"], &source)
	return fmt.Sprintf("%s %s %s", version, b["generation"], source)
}

func (f *fakeAdmin) setProxy(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proxy = code
}

func (f *fakeAdmin) setRenewCode(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewCode = code
}

func (f *fakeAdmin) setSignInCode(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signInCode = code
}

// setPublish replaces the publish allow list of the JWTs it issues from now
// on, without a notice.
func (f *fakeAdmin) setPublish(subjects ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publish = subjects
}

func (f *fakeAdmin) renewed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renewals
}

func (f *fakeAdmin) failConfigReads(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configFailures = n
}

func (f *fakeAdmin) setStatusCode(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCode = code
}

// reported answers the reports taken so far and when each came.
func (f *fakeAdmin) reported() ([]reportBody, []time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reportBody(nil), f.reports...), append([]time.Time(nil), f.reportsAt...)
}

// setConfig replaces the product section; nil is none.
func (f *fakeAdmin) setConfig(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generation++
	if v == nil {
		f.config = nil
		return
	}
	f.config, _ = json.Marshal(v)
}

func newFakeAdmin(t *testing.T, pki *testPKI) *fakeAdmin {
	t.Helper()
	f := &fakeAdmin{t: t, pki: pki, issued: map[string]bool{}, vault: map[string]*secrets.Secret{}, lifetime: time.Hour}
	f.accountKP, _ = nkeys.CreateAccount()
	f.accountID, _ = f.accountKP.PublicKey()
	f.userKP, _ = nkeys.CreateUser()
	f.publicKey, _ = f.userKP.PublicKey()
	seed, _ := f.userKP.Seed()
	f.seed = string(seed)

	f.https = httptest.NewUnstartedServer(f)
	f.https.TLS = pki.serverTLS()
	f.https.StartTLS()
	t.Cleanup(f.https.Close)
	return f
}

// httpsURL is the admin's URL with the name its certificate carries.
func (f *fakeAdmin) httpsURL() string {
	return strings.Replace(f.https.URL, "127.0.0.1", "localhost", 1)
}

// startNATS runs an embedded NATS server with TLS on port (0 for any), and
// with WebSocket on wsPort (0 for none, natsd.RANDOM_PORT for any), and
// serves the admin API over it.
func (f *fakeAdmin) startNATS(port, wsPort int) {
	f.t.Helper()
	f.startNATSServer(port, wsPort)
	f.serveNATS()
}

// startNATSServer is startNATS without the admin behind it.
func (f *fakeAdmin) startNATSServer(port, wsPort int) {
	t := f.t
	t.Helper()
	opts := &natsd.Options{Host: "127.0.0.1", Port: port, NoSigs: true, NoLog: true, TLS: true, TLSConfig: f.pki.serverTLS(), TLSTimeout: 5}
	if port == 0 {
		opts.Port = -1
	}
	if wsPort != 0 {
		opts.Websocket.Host = "127.0.0.1"
		opts.Websocket.Port = wsPort
		opts.Websocket.TLSConfig = f.pki.serverTLS()
	}
	srv, err := natsd.NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(srv.Shutdown)
	f.nats = srv
}

// serveNATS serves the admin API over the NATS server.
func (f *fakeAdmin) serveNATS() {
	t := f.t
	t.Helper()
	nc := f.serverConn()
	svc, err := natsapi.New(natsapi.Options{Service: "admin_service", Handler: f})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve(f.accountID, nc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
}

func (f *fakeAdmin) natsURL() string {
	return fmt.Sprintf("tls://localhost:%d", f.nats.Addr().(*net.TCPAddr).Port)
}

// websocketURL is the WebSocket listener's, with the certificate's name.
func (f *fakeAdmin) websocketURL() string {
	return strings.Replace(f.nats.WebsocketURL(), "127.0.0.1", "localhost", 1)
}

// serverConn is a connection of the admin's to its NATS server.
func (f *fakeAdmin) serverConn() *nats.Conn {
	nc, err := nats.Connect(f.natsURL(), nats.Secure(f.pki.clientTLS()), nats.Timeout(10*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(nc.Close)
	return nc
}

// mint issues a JWT for the agent with the admin's lifetime.
func (f *fakeAdmin) mint() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mintLocked(f.lifetime)
}

func (f *fakeAdmin) mintLocked(lifetime time.Duration) string {
	c := jwt.NewUserClaims(f.publicKey)
	c.Name = "reader"
	c.Expires = time.Now().Add(lifetime).Unix()
	c.Permissions.Pub.Allow = f.publish
	tok, err := c.Encode(f.accountKP)
	if err != nil {
		f.t.Fatal(err)
	}
	f.issued[tok] = true
	return tok
}

// bound issues a token of the agent for one service.
func (f *fakeAdmin) bound(audience string) string {
	id := user.UserBase{AccountID: f.accountID, PublicKey: f.publicKey}
	token, err := id.MintBoundToken(f.accountKP, audience, time.Now().Add(10*time.Minute))
	if err != nil {
		f.t.Error(err)
	}
	return token
}

// setAudiences names the services it makes tokens for.
func (f *fakeAdmin) setAudiences(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audiences = names
}

// configuration is the AgentConfiguration JSON the admin answers.
func (f *fakeAdmin) configuration(kind string) map[string]any {
	tok := f.mintLocked(f.lifetime)
	claims, _ := jwt.DecodeUserClaims(tok)
	return map[string]any{
		"account_id":     f.accountID,
		"host_id":        "host-1",
		"jwt":            tok,
		"seed":           f.seed,
		"certificate":    f.pki.certPEM,
		"private_key":    f.pki.keyPEM,
		"ca":             f.pki.caPEM,
		"name":           "reader",
		"kind":           kind,
		"admin_url":      f.httpsURL(),
		"transports":     f.transports,
		"jwt_expires_at": time.Unix(claims.Expires, 0).UTC(),
	}
}

// writeConfig writes a paired configuration to path.
func (f *fakeAdmin) writeConfig(path string) {
	f.mu.Lock()
	data, _ := json.Marshal(f.configuration("host"))
	f.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeAdmin) put(name string, values map[string]string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := 1
	if s, ok := f.vault[name]; ok {
		v = s.Version + 1
	}
	f.vault[name] = &secrets.Secret{Name: name, Version: v, Values: values, CreatedAt: time.Now()}
	return v
}

func (f *fakeAdmin) callsTo(path string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	transport := r.Header.Get(natsapi.HeaderTransport)
	if transport == "" {
		transport = "https"
	}
	f.calls = append(f.calls, call{method: r.Method, path: r.URL.Path, bearer: bearer, transport: transport})

	if f.proxy != 0 && transport == "https" {
		w.WriteHeader(f.proxy)
		return
	}

	authorized := func() bool {
		if !f.issued[bearer] || r.Header.Get(natsapi.HeaderAccountID) != f.accountID {
			return false
		}
		claims, err := jwt.DecodeUserClaims(bearer)
		return err == nil && claims.Expires > time.Now().Unix()
	}

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/pair":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if f.pairToken == "" || body["token"] != f.pairToken || r.Header.Get(natsapi.HeaderAccountID) != f.accountID || body["hostname"] == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "pairing token not valid"})
			return
		}
		f.pairToken, f.pairHostname = "", body["hostname"]
		writeJSON(w, http.StatusOK, f.configuration("host"))
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/signin" && f.signInCode != 0:
		w.WriteHeader(f.signInCode)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/signin":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if body["kind"] != "kubernetes" || body["credential"] != f.credential {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign-in refused"})
			return
		}
		f.signIns++
		writeJSON(w, http.StatusOK, f.configuration("kubernetes"))
	case r.Method == http.MethodPost && r.URL.Path == serviceTokenPath && f.exchangeCode != 0:
		w.WriteHeader(f.exchangeCode)
	case r.Method == http.MethodPost && r.URL.Path == serviceTokenPath && len(f.audiences) == 0:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tokens for one service are not turned on"})
	case r.Method == http.MethodPost && r.URL.Path == serviceTokenPath:
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if !authorized() {
			w.WriteHeader(http.StatusUnauthorized)
		} else if !contains(f.audiences, body["audience"]) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no such service"})
		} else {
			writeJSON(w, http.StatusOK, map[string]any{"token": f.bound(body["audience"]), "audience": body["audience"], "expires_in": 600})
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/renew" && f.renewCode != 0:
		w.WriteHeader(f.renewCode)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/renew":
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		validProof := func() bool {
			at, err := time.Parse(time.RFC3339, body["at"])
			sig, serr := base64.RawURLEncoding.DecodeString(body["signature"])
			kp, kerr := nkeys.FromPublicKey(body["public_key"])
			return err == nil && serr == nil && kerr == nil && body["public_key"] == f.publicKey &&
				time.Since(at).Abs() <= 5*time.Minute &&
				kp.Verify([]byte("renew:"+body["public_key"]+":"+body["at"]), sig) == nil
		}
		if bearer == "" {
			if !validProof() {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "renewal refused"})
				return
			}
			f.proofs++
		} else {
			if !authorized() {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			claims, _ := jwt.DecodeUserClaims(bearer)
			proved := validProof() && claims != nil && claims.Subject == body["public_key"]
			if f.requireProof {
				key := body["public_key"] + ":" + body["at"]
				if !proved || f.seenProofs[key] {
					writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "renewal refused"})
					return
				}
				if f.seenProofs == nil {
					f.seenProofs = map[string]bool{}
				}
				f.seenProofs[key] = true
			}
			if proved {
				f.bearerProofs++
			}
		}
		f.renewals++
		tok := f.mintLocked(f.lifetime)
		claims, _ := jwt.DecodeUserClaims(tok)
		writeJSON(w, http.StatusOK, map[string]any{"jwt": tok, "jwt_expires_at": time.Unix(claims.Expires, 0).UTC()})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agents/me/secrets":
		if !authorized() {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		refs := []secrets.Ref{}
		for name, s := range f.vault {
			refs = append(refs, secrets.Ref{Name: name, Version: s.Version})
		}
		writeJSON(w, http.StatusOK, refs)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agents/me/config":
		if !authorized() {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if f.configFailures > 0 {
			f.configFailures--
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "not now"})
			return
		}
		ans := map[string]any{"config": nil, "version": ""}
		if f.config != nil {
			sum := sha256.Sum256(f.config)
			ans = map[string]any{"config": f.config, "version": hex.EncodeToString(sum[:]), "generation": f.generation}
		}
		if f.saysAccess {
			c := jwt.NewUserClaims(f.publicKey)
			c.Permissions.Pub.Allow = f.publish
			ans["access_version"] = user.AccessVersion(c)
			if f.otherAccess != "" {
				ans["access_version"] = f.otherAccess
			}
		}
		writeJSON(w, http.StatusOK, ans)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/me/status" && f.statusCode != 0:
		if !authorized() {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var body reportBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not JSON"})
			return
		}
		if f.statusCode == http.StatusNoContent {
			f.reports = append(f.reports, body)
			f.reportsAt = append(f.reportsAt, time.Now())
		}
		w.WriteHeader(f.statusCode)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/secrets/") && strings.HasSuffix(r.URL.Path, "/value"):
		if !authorized() {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/secrets/"), "/value")
		s := f.vault[name]
		if s == nil || (r.URL.Query().Get("version") != "" && r.URL.Query().Get("version") != strconv.Itoa(s.Version)) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "secret not found"})
			return
		}
		writeJSON(w, http.StatusOK, s)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

// runAgent executes the agent command with short timings until ctx ends
// and answers what it wrote and how it ended.
type runResult struct {
	out, errOut bytes.Buffer
	err         error
}

func execAgent(t *testing.T, ctx context.Context, tune func(*app), args ...string) *runResult {
	t.Helper()
	root, a := newCommand(Options{Name: "test-agent"})
	a.attemptWait = 20 * time.Millisecond
	a.retryFirst = 200 * time.Millisecond
	a.pollEvery = 100 * time.Millisecond
	a.renewRetry = 100 * time.Millisecond
	if tune != nil {
		tune(a)
	}
	res := &runResult{}
	root.SetOut(&res.out)
	root.SetErr(&res.errOut)
	root.SetArgs(args)
	res.err = root.ExecuteContext(ctx)
	return res
}

// startAgent runs the agent in the background and stops it at cleanup.
func startAgent(t *testing.T, tune func(*app), args ...string) (stop func() *runResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *runResult, 1)
	go func() { done <- execAgent(t, ctx, tune, args...) }()
	var once sync.Once
	var res *runResult
	stop = func() *runResult {
		once.Do(func() {
			cancel()
			select {
			case res = <-done:
			case <-time.After(10 * time.Second):
				t.Error("the agent did not stop")
			}
		})
		return res
	}
	t.Cleanup(func() { stop() })
	return stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	eventuallyWithin(t, 10*time.Second, what, cond)
}

func eventuallyWithin(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func readStatusFile(t *testing.T, dir string) status {
	t.Helper()
	var st status
	data, err := os.ReadFile(filepath.Join(dir, StatusFileName))
	if err != nil {
		return st
	}
	json.Unmarshal(data, &st)
	return st
}
