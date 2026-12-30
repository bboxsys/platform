package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/internal/testports"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
)

func pairingTokenFor(f *fakeAdmin, url string) string {
	body, _ := json.Marshal(map[string]string{"u": url, "a": f.accountID, "s": base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))})
	return PairingTokenPrefix + base64.RawURLEncoding.EncodeToString(body)
}

func TestParsePairingToken(t *testing.T) {
	f := &fakeAdmin{accountID: "ACCOUNT"}
	p, err := parsePairingToken(pairingTokenFor(f, "https://admin.example.com"))
	if err != nil || p.URL != "https://admin.example.com" || p.AccountID != "ACCOUNT" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"", "bbp2.abc", "bbp1.!!!", pairingTokenFor(f, "http://admin.example.com")} {
		_, err := parsePairingToken(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			continue
		}
		if bad != "" && strings.Contains(err.Error(), strings.TrimPrefix(bad, "bbp1.")) {
			t.Errorf("the error quotes the token: %v", err)
		}
	}
}

func TestPair(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	token := pairingTokenFor(f, f.httpsURL())
	f.pairToken = token
	dir := filepath.Join(t.TempDir(), "conf")

	// The admin's CA is not a system root: without --ca-file the TLS
	// handshake fails, and nothing is spent.
	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "pair", token)
	if res.err == nil || !strings.Contains(res.err.Error(), "certificate") {
		t.Fatalf("pairing without the CA: %v", res.err)
	}

	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "--ca-file", pki.caFile, "pair", token)
	if res.err != nil {
		t.Fatalf("pair: %v %s", res.err, res.errOut.String())
	}
	path := filepath.Join(dir, "blackbox-agent.json")
	if m := fileMode(t, path); m != 0o600 {
		t.Fatalf("configuration mode %o", m)
	}
	cfg, err := host.AgentConfigFromFile(path)
	if err != nil || cfg.Name != "reader" || cfg.AccountID != f.accountID || cfg.Seed != f.seed {
		t.Fatalf("configuration %+v %v", cfg.Name, err)
	}
	if !strings.Contains(res.out.String(), "paired as reader") {
		t.Fatalf("output %q", res.out.String())
	}

	// The token is spent.
	res = execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "--ca-file", pki.caFile, "pair", token)
	if res.err == nil || !strings.Contains(res.err.Error(), "pairing token not valid") {
		t.Fatalf("second pairing: %v", res.err)
	}
}

// A resolver that does not answer for the host's own name does not keep the
// host from pairing: it gives the name it has of itself, and says so.
func TestPairWithoutAnAnswerForTheHostsName(t *testing.T) {
	old := lookupHostname
	t.Cleanup(func() { lookupHostname = old })
	own, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	token := pairingTokenFor(f, f.httpsURL())
	f.pairToken = token

	// Any other failure of the lookup ends the pairing, the token unspent.
	lookupHostname = func() (string, error) { return "", errors.New("no such host") }
	if res := execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "--ca-file", pki.caFile, "pair", token); res.err == nil || !strings.Contains(res.err.Error(), "error getting hostname") {
		t.Fatalf("a lookup that fails: %v", res.err)
	}
	lookupHostname = func() (string, error) { return "", host.ErrHostnameTimeout }
	res := execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "--ca-file", pki.caFile, "pair", token)
	if res.err != nil {
		t.Fatalf("pair: %v", res.err)
	}
	if !strings.Contains(res.errOut.String(), "using the name the host has of itself") {
		t.Errorf("the command does not say so: %q", res.errOut.String())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pairHostname != own {
		t.Errorf("paired as host %q, want the host's own name", f.pairHostname)
	}
}

// TestRunOverNATS runs a paired agent over NATS: it writes the granted
// secrets, follows a rotation, renews its JWT before expiry and writes it
// back, and reports itself in status.
func TestRunOverNATS(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.lifetime = 4 * time.Second
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: f.natsURL(), HandshakeFirst: false},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.put("db", map[string]string{"username": "app", "password": "first"})
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	cfgFile := filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(cfgFile)
	firstJWT := readFile(t, cfgFile)

	startAgent(t, nil, "--config-dir", dir, "run", "--secrets-dir", secretsDir)

	eventually(t, "secret written", func() bool { return secrets.LocalVersion(secretsDir, "db") == 1 })
	if got := readFile(t, filepath.Join(secretsDir, "db", "password")); got != "first" {
		t.Fatalf("password %q", got)
	}
	if m := fileMode(t, filepath.Join(secretsDir, "db", "password")); m != 0o600 {
		t.Fatalf("mode %o", m)
	}
	for _, c := range f.callsTo("/api/v1/secrets/db/value") {
		if c.transport != "nats" {
			t.Fatalf("a value was read over %s", c.transport)
		}
	}
	eventually(t, "status written", func() bool { return readStatusFile(t, dir).Transport == user.TransportNATS })
	st := readStatusFile(t, dir)
	if st.PublicKey != f.publicKey || st.AccountID != f.accountID || st.Name != "reader" {
		t.Fatalf("status %+v", st)
	}

	// A rotation notice on NATS.
	version := f.put("db", map[string]string{"username": "app", "password": "second"})
	notice, _ := json.Marshal(secrets.Ref{Name: "db", Version: version})
	nc := f.serverConn()
	nc.Publish("secrets.rotated.db", notice)
	nc.Flush()
	eventually(t, "rotation followed", func() bool { return secrets.LocalVersion(secretsDir, "db") == version })
	if got := readFile(t, filepath.Join(secretsDir, "db", "password")); got != "second" {
		t.Fatalf("password after rotation %q", got)
	}
	// The name is a link to the version's directory; the previous one is
	// gone.
	if target, err := os.Readlink(filepath.Join(secretsDir, "db")); err != nil || target != fmt.Sprintf(".db.%d", version) {
		t.Fatalf("link %q %v", target, err)
	}
	// It goes once the link names the new one.
	eventually(t, "the previous version's directory removed", func() bool {
		_, err := os.Stat(filepath.Join(secretsDir, ".db.1"))
		return os.IsNotExist(err)
	})

	// Renewal at three quarters of four seconds, written back with 0600.
	eventually(t, "JWT renewed", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.renewals > 0
	})
	eventually(t, "configuration written back", func() bool { return readFile(t, cfgFile) != firstJWT })
	if m := fileMode(t, cfgFile); m != 0o600 {
		t.Fatalf("configuration mode %o after renewal", m)
	}
	cfg, err := host.AgentConfigFromFile(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Seed != f.seed || cfg.Name != "reader" || len(cfg.Transports) != 2 {
		t.Fatalf("renewal lost keys of the configuration: %+v", cfg.Name)
	}
	claims, _ := jwt.DecodeUserClaims(cfg.JWT)
	if time.Until(time.Unix(claims.Expires, 0)) < 2*time.Second {
		t.Fatal("the written JWT is not the renewed one")
	}
	// The agent's own write does not restart it, and later calls carry the
	// new bearer.
	version = f.put("db", map[string]string{"password": "third"})
	notice, _ = json.Marshal(secrets.Ref{Name: "db", Version: version})
	nc.Publish("secrets.rotated.db", notice)
	eventually(t, "rotation after renewal", func() bool { return secrets.LocalVersion(secretsDir, "db") == version })
	calls := f.callsTo("/api/v1/secrets/db/value")
	if last := calls[len(calls)-1]; last.bearer == "" || strings.Contains(firstJWT, last.bearer) {
		t.Fatal("the read after renewal did not use the renewed JWT")
	}
	if _, err := os.Stat(filepath.Join(secretsDir, "db", "username")); !os.IsNotExist(err) {
		t.Fatal("a key the version dropped is still on disk")
	}

	// secret get and list read the files; status reads the running agent.
	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "get", "db", "--secrets-dir", secretsDir)
	if res.err != nil || res.out.String() != "third" {
		t.Fatalf("secret get: %q %v", res.out.String(), res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "list", "--secrets-dir", secretsDir)
	if res.err != nil || strings.TrimSpace(res.out.String()) != fmt.Sprintf("db  %d", version) {
		t.Fatalf("secret list: %q %v", res.out.String(), res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "status")
	if res.err != nil || !strings.Contains(res.out.String(), "nats "+f.natsURL()) || !strings.Contains(res.out.String(), f.publicKey) {
		t.Fatalf("status: %q %v", res.out.String(), res.err)
	}
}

// TestRunFallsBack starts with the NATS transports down: the agent moves
// to HTTPS after three attempts each, polls the secrets there, and moves
// back to NATS when it comes up.
func TestRunFallsBack(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	natsPort, wsPort := testports.Reserve(t), testports.Reserve(t)
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: fmt.Sprintf("tls://localhost:%d", natsPort)},
		{Kind: user.TransportWebsocket, URL: fmt.Sprintf("wss://localhost:%d", wsPort)},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.put("token", map[string]string{"value": "one"})
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	var (
		mu    sync.Mutex
		dials []string
	)
	startAgent(t, func(a *app) {
		dial := a.dialNATS
		a.dialNATS = func(o *messenger.ClientOptions) (*messenger.Client, error) {
			mu.Lock()
			dials = append(dials, o.ControllerURL)
			mu.Unlock()
			return dial(o)
		}
	}, "--config-dir", dir, "run", "--secrets-dir", secretsDir)

	eventually(t, "on https", func() bool { return readStatusFile(t, dir).Transport == user.TransportHTTPS })
	eventually(t, "secret written over https", func() bool { return secrets.LocalVersion(secretsDir, "token") == 1 })
	mu.Lock()
	first := append([]string(nil), dials...)
	mu.Unlock()
	if len(first) < 6 {
		t.Fatalf("dials before https: %d", len(first))
	}
	for i, d := range first[:6] {
		want := f.transports[i/3].URL
		if d != want {
			t.Fatalf("dial %d went to %s, want %s", i, d, want)
		}
	}
	// Rotations are found by polling.
	f.put("token", map[string]string{"value": "two"})
	eventually(t, "rotation polled", func() bool { return secrets.LocalVersion(secretsDir, "token") == 2 })
	for _, c := range f.callsTo("/api/v1/secrets/token/value") {
		if c.transport != "https" {
			t.Fatalf("read over %s", c.transport)
		}
	}

	// The first transport comes back.
	f.startNATS(natsPort, wsPort)
	eventually(t, "back on nats", func() bool { return readStatusFile(t, dir).Transport == user.TransportNATS })
	version := f.put("token", map[string]string{"value": "three"})
	notice, _ := json.Marshal(secrets.Ref{Name: "token", Version: version})
	nc := f.serverConn()
	// Notices may be published before the agent has subscribed again.
	eventually(t, "rotation followed on nats", func() bool {
		nc.Publish("secrets.rotated.token", notice)
		nc.Flush()
		return secrets.LocalVersion(secretsDir, "token") == version
	})
}

// TestRunWebsocket uses the WebSocket transport when NATS is down.
func TestRunWebsocket(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, natsd.RANDOM_PORT)
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: fmt.Sprintf("tls://localhost:%d", testports.Reserve(t)), HandshakeFirst: true},
		{Kind: user.TransportWebsocket, URL: f.websocketURL()},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.put("token", map[string]string{"value": "ws"})
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	startAgent(t, nil, "--config-dir", dir, "run", "--secrets-dir", secretsDir)
	eventually(t, "on websocket", func() bool { return readStatusFile(t, dir).Transport == user.TransportWebsocket })
	eventually(t, "secret written", func() bool { return secrets.LocalVersion(secretsDir, "token") == 1 })
	for _, c := range f.callsTo("/api/v1/secrets/token/value") {
		if c.transport != "nats" {
			t.Fatalf("read over %s", c.transport)
		}
	}
}

// TestRunSignInKubernetes signs in with a token file, keeps nothing in the
// configuration directory but its status, and signs in again before the
// JWT expires, reading the token file afresh.
func TestRunSignInKubernetes(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.lifetime = 3 * time.Second
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: f.natsURL()},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.credential = "first-projected-token"
	f.put("api", map[string]string{"key": "k"})
	dir := t.TempDir()
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte(f.credential+"\n"), 0o600)
	secretsDir := filepath.Join(t.TempDir(), "secrets")

	startAgent(t, nil, "--config-dir", dir, "--ca-file", pki.caFile, "run",
		"--signin", "kubernetes", "--admin-url", f.httpsURL(), "--token-file", tokenFile, "--secrets-dir", secretsDir)
	eventually(t, "secret written", func() bool { return secrets.LocalVersion(secretsDir, "api") == 1 })

	// The kubelet rotates the token; the next sign-in reads the new one.
	f.mu.Lock()
	f.credential = "second-projected-token"
	f.mu.Unlock()
	os.WriteFile(tokenFile, []byte("second-projected-token"), 0o600)
	eventually(t, "signed in again", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.signIns >= 2
	})
	if _, err := os.Stat(filepath.Join(dir, "blackbox-agent.json")); !os.IsNotExist(err) {
		t.Fatal("a signed-in agent wrote a configuration file")
	}
	if st := readStatusFile(t, dir); st.Kind != "kubernetes" || st.Transport != user.TransportNATS {
		t.Fatalf("status %+v", st)
	}
	// Still served after the first JWT has expired.
	version := f.put("api", map[string]string{"key": "k2"})
	notice, _ := json.Marshal(secrets.Ref{Name: "api", Version: version})
	nc := f.serverConn()
	time.Sleep(time.Second)
	nc.Publish("secrets.rotated.api", notice)
	eventually(t, "rotation after re-sign-in", func() bool { return secrets.LocalVersion(secretsDir, "api") == version })
}

func TestSignInRefused(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.credential = "right"
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte("wrong"), 0o600)
	res := execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "--ca-file", pki.caFile, "run",
		"--signin", "kubernetes", "--admin-url", f.httpsURL(), "--token-file", tokenFile)
	if res.err == nil || !strings.Contains(res.err.Error(), "sign-in refused") {
		t.Fatalf("err %v", res.err)
	}
	if bytes.Contains(res.errOut.Bytes(), []byte("wrong")) {
		t.Fatal("the token was printed")
	}
}

// TestRenewByProof renews a JWT that has expired with the seed's
// signature.
func TestRenewByProof(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.lifetime = -time.Minute
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(cfgFile)
	f.lifetime = time.Hour

	_, a := newCommand(Options{Name: "test-agent"})
	a.configFile = cfgFile
	a.configDir = dir
	s := &session{a: a}
	if err := s.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.renewDue() {
		t.Fatal("an expired JWT is not due")
	}
	if _, err := s.renew(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if f.proofs != 1 {
		t.Fatalf("proofs %d", f.proofs)
	}
	if s.renewDue() {
		t.Fatal("still due after renewal")
	}
	cfg, _ := host.AgentConfigFromFile(cfgFile)
	if cfg.JWT != s.token() {
		t.Fatal("the renewed JWT was not written")
	}
}

// TestRenewSendsProof renews by bearer with a fresh proof of the seed as
// the body, over HTTPS and over NATS, against an admin that refuses a
// bearer alone and a proof it has seen: five renewals in a row each pass
// with the bearer, none falls back to the proof alone.
func TestRenewSendsProof(t *testing.T) {
	for _, over := range []string{"https", "nats"} {
		t.Run(over, func(t *testing.T) {
			pki := newTestPKI(t)
			f := newFakeAdmin(t, pki)
			f.requireProof = true
			if over == "nats" {
				f.startNATS(0, 0)
				f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
			}
			dir := t.TempDir()
			cfgFile := filepath.Join(dir, "blackbox-agent.json")
			f.writeConfig(cfgFile)

			_, a := newCommand(Options{Name: "test-agent"})
			a.configFile = cfgFile
			a.configDir = dir
			s := &session{a: a}
			if err := s.load(context.Background()); err != nil {
				t.Fatal(err)
			}
			var l *link
			if over == "nats" {
				// No admin URL: the renewal can only go over the link.
				s.mu.Lock()
				s.cfg.AdminURL = ""
				s.mu.Unlock()
				var err error
				l, err = a.dial(context.Background(), s, f.transports[0], 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(l.close)
			}
			const chained = 5
			for i := range chained {
				if _, err := s.renew(context.Background(), l); err != nil {
					t.Fatalf("renewal %d: %v", i+1, err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.renewals != chained || f.bearerProofs != chained || f.proofs != 0 {
				t.Fatalf("renewals %d, by bearer with proof %d, by proof alone %d", f.renewals, f.bearerProofs, f.proofs)
			}
			n := 0
			for _, c := range f.calls {
				if c.path != "/api/v1/agents/renew" {
					continue
				}
				n++
				if c.bearer == "" || c.transport != over {
					t.Fatalf("renewal over %s, bearer %t", c.transport, c.bearer != "")
				}
			}
			if n != chained {
				t.Fatalf("%d renewal calls", n)
			}
		})
	}
}

func TestSecretGetFetchesWithoutFiles(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
	f.put("one", map[string]string{"value": "v1"})
	f.put("two", map[string]string{"a": "1", "b": "2"})
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "get", "one")
	if res.err != nil || res.out.String() != "v1" {
		t.Fatalf("get: %q %v", res.out.String(), res.err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets", "one")); !os.IsNotExist(err) {
		t.Fatal("a one-off read wrote files")
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "get", "two")
	if res.err == nil || !strings.Contains(res.err.Error(), "a, b") {
		t.Fatalf("two keys: %v", res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "get", "two", "b")
	if res.err != nil || res.out.String() != "2" {
		t.Fatalf("get key: %q %v", res.out.String(), res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "get", "missing")
	if res.err == nil || !strings.Contains(res.err.Error(), "not found") {
		t.Fatalf("missing: %v", res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "secret", "list")
	if res.err != nil || !strings.Contains(res.out.String(), "one") || !strings.Contains(res.out.String(), "two") {
		t.Fatalf("list: %q %v", res.out.String(), res.err)
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "status")
	if res.err != nil || !strings.Contains(res.out.String(), "not running") {
		t.Fatalf("status: %q %v", res.out.String(), res.err)
	}
}

func TestDirectories(t *testing.T) {
	cases := []struct {
		opts                  Options
		args                  []string
		configFile, secretDir string
	}{
		{Options{Name: "acme-agent", ConfigDir: "/etc/acme", SecretsDir: "/run/acme/secrets"}, nil, "/etc/acme/acme-agent.json", "/run/acme/secrets"},
		{Options{Name: "acme-agent", ConfigDir: "/etc/acme"}, []string{"--config-dir", "/tmp/x"}, "/tmp/x/acme-agent.json", "/tmp/x/secrets"},
		{Options{}, []string{"--config-dir", "/tmp/z"}, "/tmp/z/blackbox-agent.json", "/tmp/z/secrets"},
		{Options{ConfigDir: "/etc/acme"}, []string{"--config", "/tmp/y/agent.json"}, "/tmp/y/agent.json", "/tmp/y/secrets"},
	}
	for _, c := range cases {
		root, a := newCommand(c.opts)
		root.SetArgs(append(c.args, "status", "--json"))
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		_ = root.Execute()
		if a.configFile != c.configFile || a.secretsDir != c.secretDir {
			t.Errorf("%+v %v: file %s secrets %s", c.opts, c.args, a.configFile, a.secretsDir)
		}
	}
}

// checkStatus runs `status --check` and fails the test if it printed
// anything; it answers whether it exited 0.
func checkStatus(t *testing.T, dir string) bool {
	t.Helper()
	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "status", "--check")
	if res.out.Len() != 0 || res.errOut.Len() != 0 {
		t.Fatalf("status --check printed %q %q", res.out.String(), res.errOut.String())
	}
	return res.err == nil
}

// TestRunBearerFile signs in with a bearer file: the JWT alone, mode
// 0600, written again at each sign-in, removed at a clean stop; the status
// says ready once the JWT, the bearer file and the secrets are there.
func TestRunBearerFile(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.lifetime = 3 * time.Second
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: f.natsURL()},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.credential = "projected-token"
	f.put("api", map[string]string{"key": "k"})
	dir := t.TempDir()
	tokenFile := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tokenFile, []byte(f.credential), 0o600)
	secretsDir := filepath.Join(t.TempDir(), "secrets")
	bearerDir := filepath.Join(t.TempDir(), "run")
	bearerFile := filepath.Join(bearerDir, "bearer")

	if checkStatus(t, dir) {
		t.Fatal("ready before the agent ran")
	}
	stop := startAgent(t, nil, "--config-dir", dir, "--ca-file", pki.caFile, "run",
		"--signin", "kubernetes", "--admin-url", f.httpsURL(), "--token-file", tokenFile,
		"--secrets-dir", secretsDir, "--bearer-file", bearerFile)

	eventually(t, "ready", func() bool { return readStatusFile(t, dir).Ready })
	if !checkStatus(t, dir) {
		t.Fatal("status --check refused a ready agent")
	}
	if secrets.LocalVersion(secretsDir, "api") != 1 {
		t.Fatal("ready before the secret was written")
	}
	first := readFile(t, bearerFile)
	isIssued := func(tok string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.issued[tok]
	}
	if !isIssued(first) || strings.ContainsAny(first, "\n ") {
		t.Fatalf("the bearer file is not a JWT alone (%d bytes)", len(first))
	}
	if m := fileMode(t, bearerFile); m != 0o600 {
		t.Fatalf("bearer file mode %o", m)
	}

	// The next sign-in replaces it, and nothing else is left beside it.
	eventually(t, "bearer renewed", func() bool {
		got := readFile(t, bearerFile)
		return got != first && isIssued(got)
	})
	if names, _ := os.ReadDir(bearerDir); len(names) != 1 {
		t.Fatalf("%d files beside the bearer", len(names))
	}
	if !readStatusFile(t, dir).Ready {
		t.Fatal("ready was lost after a renewal")
	}

	if res := stop(); res == nil || res.err != nil {
		t.Fatalf("stop: %+v", res)
	}
	if _, err := os.Stat(bearerFile); !os.IsNotExist(err) {
		t.Fatalf("bearer file left after a clean stop: %v", err)
	}
	if checkStatus(t, dir) {
		t.Fatal("ready after the agent stopped")
	}
}

// TestReadyWaitsForSecrets keeps the status not ready while a granted
// secret cannot be written.
func TestReadyWaitsForSecrets(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
	f.put("token", map[string]string{"value": "one"})
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	// The secrets directory is a file: nothing can be written there.
	secretsDir := filepath.Join(t.TempDir(), "secrets")
	os.WriteFile(secretsDir, []byte("in the way"), 0o600)
	bearerFile := filepath.Join(t.TempDir(), "bearer")

	startAgent(t, nil, "--config-dir", dir, "run", "--secrets-dir", secretsDir, "--bearer-file", bearerFile)
	eventually(t, "on https", func() bool { return readStatusFile(t, dir).Transport == user.TransportHTTPS })
	eventually(t, "bearer written", func() bool { return readFile(t, bearerFile) != "" })
	eventually(t, "a failed sync", func() bool { return len(f.callsTo("/api/v1/agents/me/secrets")) >= 3 })
	if readStatusFile(t, dir).Ready || checkStatus(t, dir) {
		t.Fatal("ready without the secret")
	}
	os.Remove(secretsDir)
	eventually(t, "ready", func() bool { return readStatusFile(t, dir).Ready })
	if secrets.LocalVersion(secretsDir, "token") != 1 {
		t.Fatal("ready before the secret was written")
	}
	if !checkStatus(t, dir) {
		t.Fatal("status --check refused a ready agent")
	}
}

// TestCheckDeadAgent refuses a status file that says ready when its
// process is gone.
func TestCheckDeadAgent(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skip("no true command:", err)
	}
	for _, c := range []struct {
		st   status
		want bool
	}{
		{status{Ready: true, PID: os.Getpid()}, true},
		{status{Ready: false, PID: os.Getpid()}, false},
		{status{Ready: true, PID: cmd.Process.Pid}, false},
		{status{Ready: true}, false},
	} {
		data, _ := json.Marshal(c.st)
		os.WriteFile(filepath.Join(dir, StatusFileName), data, 0o600)
		if got := checkStatus(t, dir); got != c.want {
			t.Errorf("%+v: check %v", c.st, got)
		}
	}
}

func TestNATSLivenessOptions(t *testing.T) {
	_, a := newCommand(Options{Name: "test-agent"})
	var got *messenger.ClientOptions
	a.dialNATS = func(o *messenger.ClientOptions) (*messenger.Client, error) {
		got = o
		return nil, errors.New("refused")
	}
	s := &session{a: a, cfg: &host.AgentConfig{}}
	if _, err := a.dial(context.Background(), s, user.Transport{Kind: user.TransportNATS, URL: "tls://nats.example.com:4222"}, 0); err == nil {
		t.Fatal("dial answered no error")
	}
	if got == nil || got.PingInterval != 20*time.Second || got.MaxPingsOut != 2 || got.MaxReconnects != 3 {
		t.Fatalf("options %+v", got)
	}
}

// freezeProxy forwards TCP to a server until frozen; then it drops what
// it reads, keeping its connections open, and refuses new ones: a
// connection that dies without being closed.
type freezeProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	frozen bool
	conns  []net.Conn
}

func newFreezeProxy(t *testing.T, target string) *freezeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &freezeProxy{ln: ln, target: target}
	t.Cleanup(func() {
		ln.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range p.conns {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go p.pipe(c, u)
			go p.pipe(u, c)
		}
	}()
	return p
}

func (p *freezeProxy) pipe(from, to net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if err != nil {
			to.Close()
			return
		}
		p.mu.Lock()
		frozen := p.frozen
		p.mu.Unlock()
		if frozen {
			continue
		}
		if _, err := to.Write(buf[:n]); err != nil {
			from.Close()
			return
		}
	}
}

func (p *freezeProxy) freeze() {
	p.mu.Lock()
	p.frozen = true
	p.mu.Unlock()
	p.ln.Close()
}

func (p *freezeProxy) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// TestRunNoticesDeadNATS freezes the NATS connection: the pings go
// unanswered, the reconnects fail, and the agent moves to the next
// transport without trying NATS again first.
func TestRunNoticesDeadNATS(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	proxy := newFreezeProxy(t, f.nats.Addr().String())
	natsURL := fmt.Sprintf("tls://localhost:%d", proxy.port())
	f.transports = []user.Transport{
		{Kind: user.TransportNATS, URL: natsURL},
		{Kind: user.TransportHTTPS, URL: f.httpsURL()},
	}
	f.put("token", map[string]string{"value": "one"})
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	var (
		mu    sync.Mutex
		dials int
	)
	startAgent(t, func(a *app) {
		a.pingInterval = 200 * time.Millisecond
		a.reconnectWait = 50 * time.Millisecond
		a.retryFirst = time.Hour
		dial := a.dialNATS
		a.dialNATS = func(o *messenger.ClientOptions) (*messenger.Client, error) {
			mu.Lock()
			dials++
			mu.Unlock()
			return dial(o)
		}
	}, "--config-dir", dir, "run", "--secrets-dir", secretsDir)

	eventually(t, "on nats", func() bool { return readStatusFile(t, dir).Transport == user.TransportNATS })
	eventually(t, "secret written", func() bool { return secrets.LocalVersion(secretsDir, "token") == 1 })
	mu.Lock()
	before := dials
	mu.Unlock()

	proxy.freeze()
	eventually(t, "on https", func() bool { return readStatusFile(t, dir).Transport == user.TransportHTTPS })
	mu.Lock()
	after := dials
	mu.Unlock()
	if after != before {
		t.Fatalf("NATS was dialed %d more times before moving on", after-before)
	}
	f.put("token", map[string]string{"value": "two"})
	eventually(t, "polled over https", func() bool { return secrets.LocalVersion(secretsDir, "token") == 2 })
}

// A config notice renews the JWT at once: the admin sends one when the
// agent's permissions change, and a paired agent's next renewal can be
// hours away.
func TestConfigNoticeRenews(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.lifetime = time.Hour
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(cfgFile)

	startAgent(t, nil, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))
	eventually(t, "connected", func() bool { return readStatusFile(t, dir).Transport == user.TransportNATS })
	f.mu.Lock()
	before := f.renewals
	f.mu.Unlock()

	nc := f.serverConn()
	nc.Publish(user.AgentConfigSubject(f.publicKey), nil)
	nc.Flush()
	eventually(t, "renewed on the notice", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.renewals > before
	})
}
