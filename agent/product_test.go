package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
)

// productRecorder is an Options.Run that records each call.
type productRecorder struct {
	mu    sync.Mutex
	envs  []*Env
	ended int
	// openAtEnd is false once a call returned after its NATS connection
	// was closed.
	openAtEnd bool
	body      func(ctx context.Context, env *Env, n int) error
}

func newProductRecorder(body func(ctx context.Context, env *Env, n int) error) *productRecorder {
	return &productRecorder{openAtEnd: true, body: body}
}

func (p *productRecorder) run(ctx context.Context, env *Env) error {
	p.mu.Lock()
	p.envs = append(p.envs, env)
	n := len(p.envs)
	p.mu.Unlock()
	err := p.body(ctx, env, n)
	p.mu.Lock()
	p.ended++
	if env.NATS != nil && env.NATS.IsClosed() {
		p.openAtEnd = false
	}
	p.mu.Unlock()
	return err
}

func (p *productRecorder) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.envs)
}

func (p *productRecorder) env(i int) *Env {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.envs[i]
}

func (p *productRecorder) endedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

func blockUntilDone(ctx context.Context, _ *Env, _ int) error {
	<-ctx.Done()
	return nil
}

func versionOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// headerProbe is a service that records the bearer and account of each
// request.
type headerProbe struct {
	mu      sync.Mutex
	bearer  []string
	account []string
	paths   []string
}

func (h *headerProbe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.bearer = append(h.bearer, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	h.account = append(h.account, r.Header.Get(natsapi.HeaderAccountID))
	h.paths = append(h.paths, r.URL.Path)
	h.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
}

func (h *headerProbe) last() (bearer, account, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(h.bearer) - 1
	return h.bearer[n], h.account[n], h.paths[n]
}

func getThrough(t *testing.T, c *http.Client, url string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", url, resp.StatusCode)
	}
}

func TestProductRunOverNATS(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	first := map[string]any{"jobs": []string{"sweep"}}
	f.setConfig(first)
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	// A service of the agent's account, reached through Env.Client.
	probe := &headerProbe{}
	svc, err := natsapi.New(natsapi.Options{Service: "probe", Handler: probe})
	if err != nil {
		t.Fatal(err)
	}
	// Served without the account pin, so the header the client sent is
	// what the probe sees.
	if err := svc.Serve("", f.serverConn()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)

	rec := newProductRecorder(blockUntilDone)
	stop := startAgent(t, func(a *app) { a.opts.Run = rec.run }, "--config-dir", dir, "run", "--secrets-dir", secretsDir)

	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	env := rec.env(0)
	if string(env.Config) != `{"jobs":["sweep"]}` || env.Version != versionOf(t, first) {
		t.Fatalf("section %s version %s", env.Config, env.Version)
	}
	if env.Transport != user.TransportNATS || env.NATS == nil || env.AccountID != f.accountID ||
		env.PublicKey != f.publicKey || env.Name != "reader" || env.SecretsDir != secretsDir || env.Logger == nil {
		t.Fatalf("env %+v", env)
	}
	if claims, err := jwt.DecodeUserClaims(env.Token()); err != nil || claims.Subject != f.publicKey {
		t.Fatal("Token is not the agent's JWT")
	}

	// Env.Client over NATS: natsapi to the service, bearer and account on
	// every request.
	c, base, err := env.Client("probe", "https://not-used.example.com")
	if err != nil || base != "nats://probe" {
		t.Fatalf("Client: %q %v", base, err)
	}
	getThrough(t, c, base+"/api/v1/things")
	bearer, account, path := probe.last()
	if bearer != env.Token() || account != f.accountID || path != "/api/v1/things" {
		t.Fatalf("probe saw bearer set %v, account %q, path %q", bearer != "", account, path)
	}
	if _, _, err := env.Client("not a service", ""); err == nil {
		t.Fatal("a bad service name was accepted")
	}

	// A notice without a change does not restart Run.
	nc := f.serverConn()
	nc.Publish(user.AgentConfigSubject(f.publicKey), nil)
	nc.Flush()
	time.Sleep(300 * time.Millisecond)
	if rec.calls() != 1 {
		t.Fatalf("Run called %d times on a notice without a change", rec.calls())
	}

	// A changed section: Run is cancelled and called again with it.
	second := map[string]any{"jobs": []string{"sweep", "index"}}
	f.setConfig(second)
	nc.Publish(user.AgentConfigSubject(f.publicKey), nil)
	nc.Flush()
	eventually(t, "Run called again", func() bool { return rec.calls() == 2 })
	if rec.endedCount() != 1 {
		t.Fatal("the first call was not waited for")
	}
	if env := rec.env(1); env.Version != versionOf(t, second) || !strings.Contains(string(env.Config), "index") {
		t.Fatalf("second call: section %s", env.Config)
	}

	// The section goes: Run is called with none.
	f.setConfig(nil)
	nc.Publish(user.AgentConfigSubject(f.publicKey), nil)
	nc.Flush()
	eventually(t, "Run called without a section", func() bool { return rec.calls() == 3 })
	if env := rec.env(2); env.Config != nil || env.Version != "" {
		t.Fatalf("third call: section %s version %q", env.Config, env.Version)
	}

	// Stopping the agent cancels Run before the connection closes.
	stop()
	if rec.endedCount() != 3 {
		t.Fatalf("%d of 3 calls returned", rec.endedCount())
	}
	rec.mu.Lock()
	open := rec.openAtEnd
	rec.mu.Unlock()
	if !open {
		t.Fatal("Run was still going when the connection closed")
	}
}

func TestProductRunRetriesAfterAnError(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	var mu sync.Mutex
	var at []time.Time
	rec := newProductRecorder(func(ctx context.Context, env *Env, n int) error {
		mu.Lock()
		at = append(at, time.Now())
		mu.Unlock()
		if n < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	startAgent(t, func(a *app) {
		a.opts.Run = rec.run
		a.runRetry = 150 * time.Millisecond
	}, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))

	eventually(t, "Run called three times", func() bool { return rec.calls() == 3 })
	mu.Lock()
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap < 150*time.Millisecond {
			t.Fatalf("called again after %s, before the retry", gap)
		}
	}
	mu.Unlock()
	// Nil is "nothing to do": no further call without an event.
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 3 {
		t.Fatalf("Run called %d times after returning nil", rec.calls())
	}
	if env := rec.env(0); env.Config != nil || env.Version != "" {
		t.Fatalf("an agent without a section got %s", env.Config)
	}

	// A panic is an error, not the agent's end.
	rec2 := newProductRecorder(func(ctx context.Context, env *Env, n int) error {
		if n == 1 {
			panic("product bug")
		}
		<-ctx.Done()
		return nil
	})
	dir2 := t.TempDir()
	f.writeConfig(filepath.Join(dir2, "blackbox-agent.json"))
	startAgent(t, func(a *app) {
		a.opts.Run = rec2.run
		a.runRetry = 50 * time.Millisecond
	}, "--config-dir", dir2, "run", "--secrets-dir", filepath.Join(dir2, "secrets"))
	eventually(t, "Run called after a panic", func() bool { return rec2.calls() == 2 })
}

// TestProductRereadsAfterAFailedRead: a read of a changed section that
// fails while a section is known is tried again after the retry, without
// another notice. Three reads fail: the notice's, and the one the
// reconnect of the notice's renewal asks for.
func TestProductRereadsAfterAFailedRead(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	f.setConfig(map[string]any{"jobs": []string{"sweep"}})
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	rec := newProductRecorder(blockUntilDone)
	startAgent(t, func(a *app) {
		a.opts.Run = rec.run
		a.runRetry = 150 * time.Millisecond
	}, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })

	f.setConfig(map[string]any{"jobs": []string{"index"}})
	f.mu.Lock()
	f.configFailures = 3
	f.mu.Unlock()
	nc := f.serverConn()
	nc.Publish(user.AgentConfigSubject(f.publicKey), nil)
	nc.Flush()
	eventually(t, "Run called with the changed section", func() bool { return rec.calls() == 2 })
	if env := rec.env(1); !strings.Contains(string(env.Config), "index") {
		t.Fatalf("second call: section %s", env.Config)
	}
}

func TestProductRunOverHTTPS(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
	f.setConfig(map[string]any{"interval": "1h"})
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	// A product service over HTTPS, under the CA the configuration
	// carries.
	probe := &headerProbe{}
	srv := httptest.NewUnstartedServer(probe)
	srv.TLS = pki.serverTLS()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	probeURL := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	rec := newProductRecorder(func(ctx context.Context, env *Env, n int) error {
		if n == 1 {
			env.Report(map[string]any{"jobs": 2, "last": "ok"})
			env.Report([]string{"not", "an", "object"})
		}
		<-ctx.Done()
		return nil
	})
	startAgent(t, func(a *app) {
		a.opts.Run = rec.run
		a.configPoll = 100 * time.Millisecond
	}, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))

	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	env := rec.env(0)
	if env.Transport != user.TransportHTTPS || env.NATS != nil || string(env.Config) != `{"interval":"1h"}` {
		t.Fatalf("env over https: %+v", env)
	}
	if c, base, err := env.Client("probe", ""); !errors.Is(err, ErrNotOverHTTPS) || c != nil || base != "" {
		t.Fatalf("a service without an HTTPS base: %v", err)
	}
	c, base, err := env.Client("probe", probeURL+"/")
	if err != nil || base != probeURL {
		t.Fatalf("Client: %q %v", base, err)
	}
	getThrough(t, c, base+"/api/v1/things")
	bearer, account, _ := probe.last()
	if bearer != env.Token() || account != f.accountID {
		t.Fatal("the HTTPS client did not send the bearer and account")
	}

	// The report is in the status file and in both forms of status.
	eventually(t, "product status written", func() bool { return len(readStatusFile(t, dir).Product) > 0 })
	if got := string(readStatusFile(t, dir).Product); !strings.Contains(got, `"jobs": 2`) && !strings.Contains(got, `"jobs":2`) {
		t.Fatalf("product status %s", got)
	}
	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "status", "--json")
	var st map[string]json.RawMessage
	if res.err != nil || json.Unmarshal(res.out.Bytes(), &st) != nil {
		t.Fatalf("status --json: %q %v", res.out.String(), res.err)
	}
	var product map[string]any
	if json.Unmarshal(st["product"], &product) != nil || product["last"] != "ok" {
		t.Fatalf("status --json product: %s", st["product"])
	}
	res = execAgent(t, context.Background(), nil, "--config-dir", dir, "status")
	if res.err != nil || !strings.Contains(res.out.String(), "product") || !strings.Contains(res.out.String(), `"last": "ok"`) {
		t.Fatalf("status: %q %v", res.out.String(), res.err)
	}

	// The poll finds a changed section and Run starts again.
	f.setConfig(map[string]any{"interval": "2h"})
	eventually(t, "Run called again after the poll", func() bool { return rec.calls() == 2 })
	if env := rec.env(1); string(env.Config) != `{"interval":"2h"}` {
		t.Fatalf("second call: %s", env.Config)
	}
	if calls := f.callsTo("/api/v1/agents/me/config"); len(calls) < 2 || calls[0].transport != "https" {
		t.Fatalf("section reads: %+v", calls)
	}
}

func TestProductNotRunWithoutTransport(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(cfgFile)
	var doc map[string]any
	data, _ := os.ReadFile(cfgFile)
	json.Unmarshal(data, &doc)
	delete(doc, "admin_url")
	delete(doc, "transports")
	data, _ = json.Marshal(doc)
	os.WriteFile(cfgFile, data, 0o600)

	rec := newProductRecorder(blockUntilDone)
	startAgent(t, func(a *app) { a.opts.Run = rec.run }, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))
	eventually(t, "status written", func() bool { return !readStatusFile(t, dir).UpdatedAt.IsZero() })
	time.Sleep(300 * time.Millisecond)
	if rec.calls() != 0 {
		t.Fatal("Run was called without a transport")
	}
}

func TestEnvReportLimits(t *testing.T) {
	var got []json.RawMessage
	e := &Env{report: func(data json.RawMessage) { got = append(got, data) }}
	e.Report(map[string]string{"a": "b"})
	e.Report("text")
	e.Report(nil)
	e.Report(map[string]string{"big": strings.Repeat("x", MaxReportBytes)})
	e.Report(func() {})
	if len(got) != 1 || string(got[0]) != `{"a":"b"}` {
		t.Fatalf("reports %s", got)
	}
}
