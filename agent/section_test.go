package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/internal/testports"
	"github.com/bboxsys/platform/user"
	"github.com/rs/zerolog"
)

// logLines records the messages of an agent's logger.
type logLines struct {
	mu   sync.Mutex
	msgs []string
}

func (h *logLines) Run(_ *zerolog.Event, _ zerolog.Level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, msg)
}

func (h *logLines) count(part string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if strings.Contains(m, part) {
			n++
		}
	}
	return n
}

// natsAgent is a fake admin whose only transport is a NATS server on a
// port of its own, so that a test can take it down and bring it back.
type natsAgent struct {
	*fakeAdmin
	port int
	dir  string
}

func newNATSAgent(t *testing.T, up bool) *natsAgent {
	t.Helper()
	f := newFakeAdmin(t, newTestPKI(t))
	n := &natsAgent{fakeAdmin: f, port: testports.Reserve(t), dir: t.TempDir()}
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: fmt.Sprintf("tls://localhost:%d", n.port)}}
	f.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	if up {
		f.startNATS(n.port, 0)
	}
	return n
}

// TestTheAgentsNATSPortIsReserved: the port a test takes its NATS server
// down on and brings it back on is given to no connection meanwhile.
func TestTheAgentsNATSPortIsReserved(t *testing.T) {
	if n := newNATSAgent(t, false); !testports.Reserved(n.port) {
		t.Fatalf("a connection can take the port %d while the server is down", n.port)
	}
}

// notice tells the agent that its section changed.
func (n *natsAgent) notice() {
	nc := n.serverConn()
	nc.Publish(user.AgentConfigSubject(n.publicKey), nil)
	nc.Flush()
}

func (n *natsAgent) sectionFile() string { return filepath.Join(n.dir, SectionFileName) }

// start runs the agent with a quick offline wait, and a quick second read
// of the section: a NATS server that comes up answers before the admin
// behind it does.
func (n *natsAgent) start(t *testing.T, rec *productRecorder, tune func(*app), args ...string) func() *runResult {
	t.Helper()
	return startAgent(t, func(a *app) {
		if rec != nil {
			a.opts.Run = neverTwice(t, rec.run)
			a.opts.RunOffline = true
		}
		a.offlineAfter = 300 * time.Millisecond
		a.runRetry = 100 * time.Millisecond
		a.reconnectWait = 20 * time.Millisecond
		if tune != nil {
			tune(a)
		}
	}, append([]string{"--config-dir", n.dir, "run"}, args...)...)
}

// neverTwice fails the test when run is called for an agent while a call
// for the same agent is still going.
func neverTwice(t *testing.T, run func(context.Context, *Env) error) func(context.Context, *Env) error {
	var mu sync.Mutex
	active := map[string]int{}
	return func(ctx context.Context, env *Env) error {
		mu.Lock()
		active[env.ConfigDir]++
		if active[env.ConfigDir] > 1 {
			t.Errorf("Run is active %d times (offline %v)", active[env.ConfigDir], env.Offline)
		}
		mu.Unlock()
		defer func() {
			// A product takes a moment to end: a call that did not wait for
			// this one would be seen.
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			active[env.ConfigDir]--
			mu.Unlock()
		}()
		return run(ctx, env)
	}
}

// writeCopy writes a section copy as the agent with the key would have.
func writeCopy(t *testing.T, key, path string, config any, readAt time.Time) string {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	version := sectionHash(data)
	out, _ := json.Marshal(sectionCopy{PublicKey: key, Config: data, Version: version, Generation: 7, ReadAt: readAt})
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return version
}

func readCopyFile(path string) sectionCopy {
	var c sectionCopy
	data, _ := os.ReadFile(path)
	json.Unmarshal(data, &c)
	return c
}

func TestTheSectionsCopyIsWrittenReplacedAndRemoved(t *testing.T) {
	n := newNATSAgent(t, true)
	first := map[string]any{"prompt": "a prompt that is nobody else's"}
	n.setConfig(first)
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	n.start(t, rec, func(a *app) { a.l.AttachHook(lines) })

	eventually(t, "copy written", func() bool { return readCopyFile(n.sectionFile()).Version == versionOf(t, first) })
	if m := fileMode(t, n.sectionFile()); m != 0o600 {
		t.Fatalf("copy mode %o", m)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(readFile(t, n.sectionFile())), &keys); err != nil || len(keys) != 5 {
		t.Fatalf("copy keys %d %v", len(keys), err)
	}
	c := readCopyFile(n.sectionFile())
	if c.PublicKey != n.publicKey || string(c.Config) != `{"prompt":"a prompt that is nobody else's"}` || c.Generation != 1 || time.Since(c.ReadAt) > time.Minute {
		t.Fatalf("copy %+v", c)
	}
	eventually(t, "section in the status", func() bool { return readStatusFile(t, n.dir).Section != nil })
	st := readStatusFile(t, n.dir).Section
	if st.Version != c.Version || st.Generation != 1 || st.Source != "hub" || st.ReadAt.IsZero() {
		t.Fatalf("status section %+v", st)
	}
	if strings.Contains(readFile(t, filepath.Join(n.dir, StatusFileName)), "nobody") {
		t.Fatal("the status file holds the section")
	}
	res := execAgent(t, context.Background(), nil, "--config-dir", n.dir, "status")
	if res.err != nil || !strings.Contains(res.out.String(), c.Version) || !strings.Contains(res.out.String(), "hub, read ") || strings.Contains(res.out.String(), "nobody") {
		t.Fatalf("status: %q %v", res.out.String(), res.err)
	}

	second := map[string]any{"prompt": "another"}
	n.setConfig(second)
	n.notice()
	eventually(t, "copy replaced", func() bool {
		c := readCopyFile(n.sectionFile())
		return c.Version == versionOf(t, second) && c.Generation == 2
	})
	if left, _ := filepath.Glob(filepath.Join(n.dir, ".section.json.*")); len(left) != 0 {
		t.Fatalf("temporary files left: %d", len(left))
	}

	n.setConfig(nil)
	n.notice()
	eventually(t, "copy removed", func() bool {
		_, err := os.Stat(n.sectionFile())
		return errors.Is(err, os.ErrNotExist)
	})
	eventually(t, "run without a section", func() bool { return rec.calls() == 3 })
	if env := rec.env(2); env.Config != nil || env.Version != "" || env.Generation != 0 {
		t.Fatalf("env without a section: %q %d", env.Version, env.Generation)
	}
	if lines.count("nobody") != 0 {
		t.Fatal("the section was logged")
	}
}

// TestAGoodReadEndsTheWaitBeforeItsCopyIsWritten: once the section is read,
// the product does not run offline from the copy of that very read, however
// long the copy takes to write.
func TestAGoodReadEndsTheWaitBeforeItsCopyIsWritten(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	n.failConfigReads(1 << 30)
	rec := newProductRecorder(blockUntilDone)
	started := make(chan *app, 1)
	n.start(t, rec, func(a *app) {
		a.offlineAfter = 3 * time.Second
		started <- a
	})
	a := <-started
	reads := func() int { return len(n.callsTo("/api/v1/agents/me/config")) }
	eventually(t, "a read that fails", func() bool { return reads() > 0 })
	func() {
		// The copy of the read that succeeds waits for the lock until the
		// wait for that read would have ended.
		a.copyMu.Lock()
		defer a.copyMu.Unlock()
		n.failConfigReads(0)
		before := reads()
		eventually(t, "a read that succeeds", func() bool { return reads() > before })
		time.Sleep(a.offlineAfter + 500*time.Millisecond)
	}()
	eventually(t, "Run called", func() bool { return rec.calls() > 0 })
	if rec.env(0).Offline {
		t.Fatal("the product runs offline from the section just read")
	}
}

// The copy holds the bytes that came, whatever a JSON encoder would make of
// them: which characters one escapes is not the same in every Go version.
func TestTheCopyHoldsTheBytesTheVersionIsOf(t *testing.T) {
	_, a := newCommand(Options{Name: "test-agent", RunOffline: true, Run: func(context.Context, *Env) error { return nil }})
	a.sectionFile = filepath.Join(t.TempDir(), SectionFileName)
	for name, section := range map[string]string{
		"as the admin stores one": `{"p":"a \u003c b \u0026\u0026 c \u003e d","q":"\\u003c \" \u00e9","r":"\u2028"}`,
		"nothing escaped":         `{"p":"a < b && c > d","q":"é \/","r":"` + "\u2028\u2029" + `"}`,
		"spaces and numbers":      `{ "n" : 1.0e2,` + "\n" + ` "big": 12345678901234567890, "n": 2 }`,
		"no UTF-8":                "{\"p\":\"\xff\"}",
	} {
		// As it comes off the wire.
		var ans struct {
			Config json.RawMessage `json:"config"`
		}
		if err := json.NewDecoder(strings.NewReader(`{"config":` + section + `,"version":""}`)).Decode(&ans); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a.keepSection(Section{Config: ans.Config, Version: sectionHash([]byte(section)), Generation: 3}, "KEY", time.Now())
		c, err := a.usableCopy("KEY")
		if err != nil || string(c.Config) != section || c.Generation != 3 || c.PublicKey != "KEY" || time.Since(c.ReadAt) > time.Minute {
			t.Fatalf("%s: copy %+v %v", name, c, err)
		}
	}
	// Bytes the version is not of are not kept, nor what was kept before.
	a.keepSection(Section{Config: json.RawMessage(`{}`), Version: sectionHash([]byte("other"))}, "KEY", time.Now())
	if _, err := os.Stat(a.sectionFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a copy that does not hold was kept: %v", err)
	}
}

func TestACopyThatCannotBeWrittenIsOneWarning(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	// The folder of the file is a file.
	blocked := filepath.Join(t.TempDir(), "in-the-way")
	os.WriteFile(blocked, nil, 0o600)
	n.start(t, rec, func(a *app) { a.l.AttachHook(lines) }, "--section-file", filepath.Join(blocked, "section.json"))
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	n.setConfig(map[string]any{"n": 2})
	n.notice()
	eventually(t, "Run called again", func() bool { return rec.calls() == 2 })
	if got := lines.count("copy cannot be kept"); got != 1 {
		t.Fatalf("%d warnings", got)
	}
	if _, err := os.Stat(n.sectionFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("--section-file did not move the copy")
	}
}

func TestNoSectionCopyKeepsNoneAndRunsNothingOffline(t *testing.T) {
	n := newNATSAgent(t, false)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": 1}, time.Now())
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, nil, "--no-section-copy")
	time.Sleep(time.Second)
	if rec.calls() != 0 {
		t.Fatal("the product ran offline without a copy")
	}
	if _, err := os.Stat(n.sectionFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a copy from before is still there")
	}
	n.setConfig(map[string]any{"n": 1})
	n.startNATS(n.port, 0)
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	if _, err := os.Stat(n.sectionFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a copy was written")
	}
}

func TestSectionMaxAgeIsPositive(t *testing.T) {
	res := execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "run", "--section-max-age", "0s")
	if res.err == nil || !strings.Contains(res.err.Error(), "--section-max-age") {
		t.Fatalf("err %v", res.err)
	}
	if _, a := newCommand(Options{}); a.sectionMaxAge != DefaultSectionMaxAge {
		t.Fatalf("default %s", a.sectionMaxAge)
	}
	if _, a := newCommand(Options{SectionMaxAge: time.Hour}); a.sectionMaxAge != time.Hour {
		t.Fatalf("the product's default %s", a.sectionMaxAge)
	}
}

func TestACopyOfAWrongHashOrPastItsAgeIsNotUsed(t *testing.T) {
	for name, write := range map[string]func(t *testing.T, key, path string){
		"none": func(*testing.T, string, string) {},
		"wrong hash": func(t *testing.T, key, path string) {
			writeCopy(t, key, path, map[string]any{"n": 1}, time.Now())
			data := strings.Replace(readFile(t, path), `{"n":1}`, `{"n":2}`, 1)
			os.WriteFile(path, []byte(data), 0o600)
		},
		"too old": func(t *testing.T, key, path string) {
			writeCopy(t, key, path, map[string]any{"n": 1}, time.Now().Add(-25*time.Hour))
		},
		"not JSON": func(t *testing.T, key, path string) { os.WriteFile(path, []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newNATSAgent(t, false)
			write(t, n.publicKey, n.sectionFile())
			rec := newProductRecorder(blockUntilDone)
			lines := &logLines{}
			n.start(t, rec, func(a *app) { a.l.AttachHook(lines) })
			time.Sleep(time.Second)
			want := 1
			if name == "none" {
				want = 0
			}
			eventually(t, "the line", func() bool { return lines.count("copy is not used") >= want })
			if got := lines.count("copy is not used"); got != want {
				t.Fatalf("%d lines, want %d", got, want)
			}
			if rec.calls() != 0 {
				t.Fatal("the product ran")
			}
		})
	}
}

func TestTheProductRunsFromTheCopyUntilALinkComesUp(t *testing.T) {
	n := newNATSAgent(t, false)
	kept := map[string]any{"jobs": "kept"}
	version := writeCopy(t, n.publicKey, n.sectionFile(), kept, time.Now().Add(-time.Hour))
	n.setConfig(map[string]any{"jobs": "current"})
	rec := newProductRecorder(func(ctx context.Context, env *Env, n int) error {
		env.Report(map[string]int{"call": n})
		<-ctx.Done()
		return nil
	})
	begun := time.Now()
	n.start(t, rec, func(a *app) { a.opts.Live = true })
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	if waited := time.Since(begun); waited < 300*time.Millisecond {
		t.Fatalf("run offline after %s", waited)
	}
	env := rec.env(0)
	if !env.Offline || env.Transport != "" || env.NATS != nil || string(env.Config) != `{"jobs":"kept"}` || env.Version != version || env.Generation != 7 {
		t.Fatalf("offline env: offline %v transport %q version %q generation %d", env.Offline, env.Transport, env.Version, env.Generation)
	}
	if env.Name != "reader" || env.AccountID != n.accountID || env.PublicKey != n.publicKey || env.ConfigDir != n.dir || env.SecretsDir != filepath.Join(n.dir, "secrets") {
		t.Fatalf("offline identity: %q %q", env.Name, env.PublicKey)
	}
	if c, base, err := env.Client("probe", "https://probe.example.com"); !errors.Is(err, ErrOffline) || c != nil || base != "" {
		t.Fatalf("Client offline: %v", err)
	}
	eventually(t, "status offline", func() bool {
		st := readStatusFile(t, n.dir)
		return st.Transport == "" && st.Section != nil && st.Section.Source == "copy" && len(st.Product) > 0
	})

	n.startNATS(n.port, 0)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 2 })
	if rec.endedCount() != 1 {
		t.Fatal("the offline run was not waited for")
	}
	if env := rec.env(1); env.Offline || env.Transport != user.TransportNATS || env.NATS == nil || string(env.Config) != `{"jobs":"current"}` {
		t.Fatalf("env on the link: offline %v, %s", env.Offline, env.Config)
	}
	eventually(t, "status on the link", func() bool {
		st := readStatusFile(t, n.dir)
		return st.Transport == user.TransportNATS && st.Section != nil && st.Section.Source == "hub"
	})

	// The link drops: the copy just read takes over.
	n.nats.Shutdown()
	eventually(t, "Run called offline again", func() bool { return rec.calls() == 3 })
	if env := rec.env(2); !env.Offline || string(env.Config) != `{"jobs":"current"}` {
		t.Fatalf("env after the drop: offline %v, %s", env.Offline, env.Config)
	}
}

// A proxy that stays up in front of a hub that is down is a link over HTTPS
// on which nothing can be read: the product runs from the copy, however
// often that link is given up and opened again, until the first good read.
func TestTheOfflineRunGoesOnBehindAProxyWithoutAHub(t *testing.T) {
	for name, tune := range map[string]func(*app){
		"one link":   func(a *app) { a.pollEvery = time.Hour },
		"many links": func(a *app) { a.pollEvery = 30 * time.Millisecond },
	} {
		for _, code := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
			t.Run(fmt.Sprintf("%s, %d", name, code), func(t *testing.T) {
				t.Parallel()
				n := newNATSAgent(t, false)
				n.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: n.httpsURL()}}
				n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
				writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
				n.setConfig(map[string]any{"n": "current"})
				n.setProxy(code)
				rec := newProductRecorder(blockUntilDone)
				lines := &logLines{}
				begun := time.Now()
				n.start(t, rec, func(a *app) {
					a.l.AttachHook(lines)
					tune(a)
				})
				eventually(t, "a link", func() bool { return lines.count("connected") > 0 })
				eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
				if waited := time.Since(begun); waited < 300*time.Millisecond {
					t.Fatalf("run offline after %s", waited)
				}
				if env := rec.env(0); !env.Offline || string(env.Config) != `{"n":"kept"}` {
					t.Fatalf("offline %v, %s", env.Offline, env.Config)
				}
				time.Sleep(time.Second)
				if name == "many links" {
					eventually(t, "a link lost", func() bool { return lines.count("connection lost") > 0 })
				}
				if rec.calls() != 1 || rec.endedCount() != 0 {
					t.Fatalf("%d calls, %d ended while nothing could be read", rec.calls(), rec.endedCount())
				}
				if lost := lines.count("connection lost"); (lost > 0) != (name == "many links") {
					t.Fatalf("%d links lost", lost)
				}

				lost := lines.count("connection lost")
				n.setProxy(0)
				onLink := func() bool {
					env := rec.env(rec.calls() - 1)
					return !env.Offline && env.Transport == user.TransportHTTPS && string(env.Config) == `{"n":"current"}`
				}
				eventually(t, "Run called on the link", onLink)
				time.Sleep(600 * time.Millisecond)
				// A link the proxy refused just before may be given up after
				// the first good read. Run is then called again on the next
				// link, and before it offline when that link takes longer than
				// the wait: once each for a link lost, and for nothing else.
				if !onLink() || rec.endedCount() != rec.calls()-1 {
					t.Fatalf("%d calls, %d ended after the hand-over", rec.calls(), rec.endedCount())
				}
				onLinks, offline := 0, 0
				for i := range rec.calls() {
					if rec.env(i).Offline {
						offline++
					} else {
						onLinks++
					}
				}
				if lost = lines.count("connection lost") - lost; onLinks > 1+lost || offline > 1+lost {
					t.Fatalf("%d calls on a link and %d offline, with %d links lost after the hand-over", onLinks, offline, lost)
				}
			})
		}
	}
}

// NATS answers before the admin behind it does.
func TestTheOfflineRunGoesOnUntilTheAdminAnswers(t *testing.T) {
	n := newNATSAgent(t, false)
	version := writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setConfig(map[string]any{"n": "current"})
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) { a.opts.Live = true })
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	n.startNATSServer(n.port, 0)
	eventually(t, "on nats, from the copy", func() bool {
		st := readStatusFile(t, n.dir)
		return st.Transport == user.TransportNATS && st.Section != nil && st.Section.Source == "copy" && st.Section.Version == version
	})
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 1 || rec.endedCount() != 0 {
		t.Fatalf("%d calls, %d ended without the admin", rec.calls(), rec.endedCount())
	}
	if c, _, err := rec.env(0).Client("probe", ""); !errors.Is(err, ErrOffline) || c != nil {
		t.Fatalf("Client of the offline run: %v", err)
	}

	// The admin answers, but not for the section yet.
	n.failConfigReads(1 << 30)
	n.serveNATS()
	n.notice()
	eventually(t, "a failed read", func() bool { return len(n.callsTo("/api/v1/agents/me/config")) > 0 })
	if rec.calls() != 1 {
		t.Fatal("a failed read ended the offline run")
	}
	n.failConfigReads(0)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 2 })
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 2 || rec.endedCount() != 1 || rec.env(1).Offline {
		t.Fatalf("%d calls, %d ended after the hand-over", rec.calls(), rec.endedCount())
	}
}

// A link that comes up within the wait does not end it; a good read does.
func TestAGoodReadWithinTheWaitEndsIt(t *testing.T) {
	n := newNATSAgent(t, true)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setConfig(map[string]any{"n": "current"})
	n.failConfigReads(2)
	rec := newProductRecorder(blockUntilDone)
	const wait = 5 * time.Second
	begun := make(chan time.Time, 1)
	n.start(t, rec, func(a *app) { a.offlineAfter = wait; begun <- time.Now() })
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	time.Sleep(time.Until((<-begun).Add(wait + time.Second)))
	if rec.calls() != 1 || rec.env(0).Offline {
		t.Fatalf("%d calls, the first offline %v", rec.calls(), rec.env(0).Offline)
	}
}

// TestAWaitEndedWhileTheCopyIsReadRunsNothing: a good read that comes while
// the offline run looks at the copy may have written that copy; the run then
// calls no product, and says nothing of one.
func TestAWaitEndedWhileTheCopyIsReadRunsNothing(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	dir := t.TempDir()
	rec := newProductRecorder(blockUntilDone)
	_, a := newCommand(Options{Name: "test-agent", RunOffline: true, Run: rec.run})
	lines := &logLines{}
	a.l.AttachHook(lines)
	a.configDir, a.configFile, a.sectionFile = dir, filepath.Join(dir, "blackbox-agent.json"), filepath.Join(dir, SectionFileName)
	a.sectionMaxAge = time.Hour
	f.writeConfig(a.configFile)
	s := &session{a: a}
	if err := s.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	writeCopy(t, s.publicKey(), a.sectionFile, map[string]any{"n": 1}, time.Now())

	o := &offline{a: a, s: s}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	o.run(ended)
	if rec.calls() != 0 || lines.count("running the product from its copy") != 0 {
		t.Fatalf("%d calls of a product whose wait has ended", rec.calls())
	}

	// The same copy is run from while the wait stands.
	going, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); o.run(going) }()
	defer func() { cancel(); <-done }()
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 && rec.env(0).Offline })
}

// Reads that fail on a link whose product runs change nothing.
func TestFailedReadsLeaveTheProductRunning(t *testing.T) {
	n := newNATSAgent(t, false)
	n.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: n.httpsURL()}}
	n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	n.setConfig(map[string]any{"n": 1})
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) {
		a.configPoll = 50 * time.Millisecond
		a.pollEvery = time.Hour
	})
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	n.setProxy(http.StatusServiceUnavailable)
	before := len(n.callsTo("/api/v1/agents/me/config"))
	eventually(t, "ten failed reads", func() bool { return len(n.callsTo("/api/v1/agents/me/config")) >= before+10 })
	time.Sleep(600 * time.Millisecond)
	if rec.calls() != 1 || rec.endedCount() != 0 || rec.env(0).Offline {
		t.Fatalf("%d calls, %d ended", rec.calls(), rec.endedCount())
	}
	n.setProxy(0)
	n.setConfig(map[string]any{"n": 2})
	eventually(t, "Run called with the change", func() bool { return rec.calls() == 2 })
	if env := rec.env(1); env.Offline || string(env.Config) != `{"n":2}` {
		t.Fatalf("offline %v, %s", env.Offline, env.Config)
	}
}

func TestTheCopysAgeEndsTheOfflineRunBesideALink(t *testing.T) {
	n := newNATSAgent(t, true)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now().Add(-time.Hour))
	n.setConfig(map[string]any{"n": "current"})
	n.failConfigReads(1 << 30)
	n.setStatusCode(http.StatusNoContent)
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	n.start(t, rec, func(a *app) {
		a.l.AttachHook(lines)
		a.sectionMaxAge = time.Hour + 5*time.Second
	})
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	version := readCopyFile(n.sectionFile()).Version
	eventually(t, "reported from the copy", func() bool {
		r := lastReport(n.fakeAdmin)
		return r != nil && r.section() == version+" 7 copy"
	})
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "status without a section", func() bool {
		st := readStatusFile(t, n.dir)
		return st.Section == nil && st.Transport == user.TransportNATS
	})
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 1 || lines.count("copy is too old") != 1 {
		t.Fatalf("%d calls, %d lines", rec.calls(), lines.count("copy is too old"))
	}
	n.failConfigReads(0)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 2 })
	if rec.env(1).Offline {
		t.Fatal("the call after a good read is offline")
	}
}

func TestTheOfflineRunEndsWhenTheCopyIsTooOld(t *testing.T) {
	n := newNATSAgent(t, false)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": 1}, time.Now().Add(-time.Hour))
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	n.start(t, rec, func(a *app) {
		a.l.AttachHook(lines)
		a.sectionMaxAge = time.Hour + 1500*time.Millisecond
	})
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "one line", func() bool { return lines.count("copy is too old") == 1 })
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 1 || lines.count("copy is too old") != 1 {
		t.Fatalf("%d calls, %d lines", rec.calls(), lines.count("copy is too old"))
	}
	if st := readStatusFile(t, n.dir); st.Section != nil {
		t.Fatalf("status still names a section: %+v", st.Section)
	}
}

func TestAnOfflineRunThatFailsIsCalledAgain(t *testing.T) {
	n := newNATSAgent(t, false)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": 1}, time.Now())
	rec := newProductRecorder(func(ctx context.Context, _ *Env, n int) error {
		if n == 1 {
			return errors.New("not yet")
		}
		<-ctx.Done()
		return nil
	})
	n.start(t, rec, func(a *app) { a.runRetry = 50 * time.Millisecond })
	eventually(t, "Run called again", func() bool { return rec.calls() == 2 })
	if !rec.env(1).Offline {
		t.Fatal("the second call is not offline")
	}
}

// signedIn is a fake admin that a pod signs in at over HTTPS, and the
// arguments of the pod's agent. away takes the admin down.
type signedIn struct {
	*fakeAdmin
	dir, sectionFile string
	args             []string
	mu               sync.Mutex
	gone             bool
}

func (p *signedIn) away(gone bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone = gone
}

func newSignedIn(t *testing.T) *signedIn {
	t.Helper()
	pki := newTestPKI(t)
	p := &signedIn{fakeAdmin: newFakeAdmin(t, pki), dir: t.TempDir()}
	p.credential = "projected-token"
	p.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: p.httpsURL()}}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(p.credential), 0o600); err != nil {
		t.Fatal(err)
	}
	p.sectionFile = filepath.Join(t.TempDir(), "section.json")
	inner := p.https.Config.Handler
	p.https.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		gone := p.gone
		p.mu.Unlock()
		if gone {
			panic(http.ErrAbortHandler)
		}
		inner.ServeHTTP(w, r)
	})
	p.args = []string{"--config-dir", p.dir, "--ca-file", pki.caFile, "run", "--signin", "kubernetes",
		"--admin-url", p.httpsURL(), "--token-file", tokenFile, "--section-file", p.sectionFile}
	return p
}

// A pod runs from its copy once it signed in, never before: until then
// nothing says whose section the copy is.
func TestAPodRunsFromItsCopyOnlyAfterItSignedIn(t *testing.T) {
	p := newSignedIn(t)
	p.setConfig(map[string]any{"n": 2})
	rec := newProductRecorder(blockUntilDone)
	tune := func(a *app) {
		a.opts.Run = neverTwice(t, rec.run)
		a.opts.RunOffline = true
		a.offlineAfter = 100 * time.Millisecond
		a.runRetry = 100 * time.Millisecond
	}

	// A cold start with the hub away waits, runs nothing and leaves the copy.
	writeCopy(t, p.publicKey, p.sectionFile, map[string]any{"n": 1}, time.Now())
	p.away(true)
	stop := startAgent(t, tune, p.args...)
	time.Sleep(time.Second)
	if rec.calls() != 0 || readCopyFile(p.sectionFile).PublicKey != p.publicKey || checkStatus(t, p.dir) {
		t.Fatalf("a cold start without the hub: %d calls", rec.calls())
	}
	if res := stop(); res == nil || res.err != nil {
		t.Fatalf("stopped while it waited: %+v", res)
	}

	// The hub is there for the sign-in and not for the section: the copy
	// names the agent that signed in.
	startAgent(t, tune, p.args...)
	time.Sleep(200 * time.Millisecond)
	p.failConfigReads(1 << 30)
	p.away(false)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	if env := rec.env(0); !env.Offline || env.Name != "reader" || env.PublicKey != p.publicKey || string(env.Config) != `{"n":1}` {
		t.Fatalf("offline env: offline %v, %q, %s", env.Offline, env.Name, env.Config)
	}
	p.failConfigReads(0)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 2 })

	// The hub goes away under the running pod, which knows who it is.
	p.away(true)
	eventually(t, "Run called offline again", func() bool { return rec.calls() == 3 })
	if env := rec.env(2); !env.Offline || string(env.Config) != `{"n":2}` {
		t.Fatalf("offline %v, %s", env.Offline, env.Config)
	}
}

// Without Options.RunOffline Run is never called without a connection. The
// copy is kept all the same, for the day the product turns it on.
func TestWithoutRunOfflineTheProductNeverRunsFromTheCopy(t *testing.T) {
	n := newNATSAgent(t, false)
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setConfig(map[string]any{"n": "current"})
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) { a.opts.RunOffline = false })
	time.Sleep(time.Second)
	if rec.calls() != 0 {
		t.Fatal("Run was called without a connection")
	}
	n.startNATS(n.port, 0)
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	n.nats.Shutdown()
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	time.Sleep(time.Second)
	if rec.calls() != 1 || rec.env(0).Offline || rec.env(0).NATS == nil {
		t.Fatalf("%d calls, the first offline %v", rec.calls(), rec.env(0).Offline)
	}
	if c := readCopyFile(n.sectionFile()); string(c.Config) != `{"n":"current"}` || c.PublicKey != n.publicKey {
		t.Fatalf("copy %s", c.Config)
	}
}

func TestACopyOfAnotherAgentIsRemoved(t *testing.T) {
	for name, key := range map[string]string{"another key": "UANOTHER", "no key": ""} {
		for _, offline := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, RunOffline %v", name, offline), func(t *testing.T) {
				t.Parallel()
				n := newNATSAgent(t, false)
				writeCopy(t, key, n.sectionFile(), map[string]any{"n": 1}, time.Now())
				rec := newProductRecorder(blockUntilDone)
				lines := &logLines{}
				if res := execAgent(t, context.Background(), nil, "--config-dir", n.dir, "status"); res.err != nil || strings.Contains(res.out.String(), "section") {
					t.Fatalf("status names another agent's section: %v", res.err)
				}
				n.start(t, rec, func(a *app) {
					a.opts.RunOffline = offline
					a.l.AttachHook(lines)
				})
				eventually(t, "copy removed", func() bool { return !exists(n.sectionFile()) })
				time.Sleep(600 * time.Millisecond)
				if rec.calls() != 0 || lines.count("copy is removed") != 1 {
					t.Fatalf("%d calls, %d lines", rec.calls(), lines.count("copy is removed"))
				}
			})
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// startBehindProxy runs a paired agent offline behind a proxy without a hub.
func startBehindProxy(t *testing.T, tune func(*app)) (*natsAgent, *productRecorder, *logLines) {
	t.Helper()
	n := newNATSAgent(t, false)
	n.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: n.httpsURL()}}
	n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setConfig(map[string]any{"n": "current"})
	n.setProxy(http.StatusServiceUnavailable)
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	n.start(t, rec, func(a *app) {
		a.l.AttachHook(lines)
		if tune != nil {
			tune(a)
		}
	})
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	return n, rec, lines
}

// The hub is back and answers 401 for the section: the agent is not on
// record. Nothing runs from a copy until a good read has written another.
func TestARefusedSectionReadEndsTheOfflineRunAndTheCopy(t *testing.T) {
	n, rec, lines := startBehindProxy(t, nil)
	n.setProxy(http.StatusUnauthorized)
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "copy removed", func() bool { return !exists(n.sectionFile()) })
	// The refusals go on over many links, and then the hub goes again.
	time.Sleep(time.Second)
	n.setProxy(http.StatusServiceUnavailable)
	time.Sleep(time.Second)
	if rec.calls() != 1 || lines.count("refused this agent's identity") != 1 {
		t.Fatalf("%d calls, %d lines", rec.calls(), lines.count("refused this agent's identity"))
	}
	if st := readStatusFile(t, n.dir); st.Section != nil {
		t.Fatalf("status still names a section: %+v", st.Section)
	}

	// The last call, not a count of them: a link refused just before the hub
	// is back may be given up after the first good read, and Run is then
	// called once more on the next.
	last := func() *Env { return rec.env(rec.calls() - 1) }
	lost := lines.count("connection lost")
	n.setProxy(0)
	eventually(t, "Run called on the link", func() bool { return !last().Offline })
	eventually(t, "a copy again", func() bool { return exists(n.sectionFile()) })
	// Since the refusal Run was called for the good read and, on the next link
	// or offline before it, for a link lost after one; for nothing else.
	onLinks, offline := 0, 0
	for i := 1; i < rec.calls(); i++ {
		if rec.env(i).Offline {
			offline++
		} else {
			onLinks++
		}
	}
	if lost = lines.count("connection lost") - lost; onLinks > 1+lost || offline > lost {
		t.Fatalf("%d calls on a link and %d offline since the refusal, with %d links lost since the hub is back", onLinks, offline, lost)
	}
	n.setProxy(http.StatusServiceUnavailable)
	eventually(t, "Run called offline again", func() bool { return last().Offline })
	if env := last(); string(env.Config) != `{"n":"current"}` {
		t.Fatalf("offline with %s", env.Config)
	}
}

// The admin has no 403 for an agent it does not know: one is a proxy's, and
// changes nothing, as its 5xx do.
func TestAForbiddenSectionReadChangesNothing(t *testing.T) {
	n, rec, _ := startBehindProxy(t, nil)
	n.setProxy(http.StatusForbidden)
	time.Sleep(time.Second)
	if rec.calls() != 1 || rec.endedCount() != 0 || !exists(n.sectionFile()) {
		t.Fatalf("%d calls, %d ended, copy there %v", rec.calls(), rec.endedCount(), exists(n.sectionFile()))
	}
}

// A JWT that ran out while the hub was away is refused whoever holds it:
// the renewal says whether the agent is on record.
func TestAnExpiredJWTIsNoRefusedIdentity(t *testing.T) {
	n := newNATSAgent(t, false)
	n.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: n.httpsURL()}}
	n.lifetime = time.Second
	n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setConfig(map[string]any{"n": "current"})
	n.setRenewCode(http.StatusServiceUnavailable)
	time.Sleep(1100 * time.Millisecond)
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, nil)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	eventually(t, "reads refused", func() bool { return len(n.callsTo(configPath)) >= 5 })
	if rec.endedCount() != 0 || !exists(n.sectionFile()) {
		t.Fatalf("%d ended, copy there %v", rec.endedCount(), exists(n.sectionFile()))
	}
	// The renewal is refused too: that is the agent.
	n.setRenewCode(http.StatusUnauthorized)
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "copy removed", func() bool { return !exists(n.sectionFile()) })
}

// No link comes up, and the renewal is refused at the admin's own address.
func TestARefusedRenewalEndsTheOfflineRunWithoutALink(t *testing.T) {
	n := newNATSAgent(t, false)
	n.lifetime = 4 * time.Second
	n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	n.setRenewCode(http.StatusUnauthorized)
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, nil)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	if len(n.callsTo("/api/v1/agents/renew")) != 0 {
		t.Fatal("renewed before the offline run")
	}
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "copy removed", func() bool { return !exists(n.sectionFile()) })
	time.Sleep(500 * time.Millisecond)
	if rec.calls() != 1 {
		t.Fatalf("%d calls", rec.calls())
	}
}

// An admin that cannot judge the sign-in yet answers 503: a pod that starts
// asks again, less and less often, and one that runs keeps its offline run
// and its copy.
func TestASignInThatCannotBeJudgedYetRefusesNothing(t *testing.T) {
	p := newSignedIn(t)
	p.lifetime = 2 * time.Second
	p.setConfig(map[string]any{"n": 1})
	p.failConfigReads(1 << 30)
	p.setSignInCode(http.StatusServiceUnavailable)
	writeCopy(t, p.publicKey, p.sectionFile, map[string]any{"n": 1}, time.Now())
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	startAgent(t, func(a *app) {
		a.l.AttachHook(lines)
		a.opts.Run = neverTwice(t, rec.run)
		a.opts.RunOffline = true
		a.offlineAfter = 100 * time.Millisecond
		a.renewRetry = 200 * time.Millisecond
	}, p.args...)
	const signIn = "/api/v1/agents/signin"
	time.Sleep(time.Second)
	// 20, 40, 80, 160 and then 200 ms apart.
	if asked := len(p.callsTo(signIn)); asked < 3 || asked > 10 || rec.calls() != 0 || lines.count("cannot sign in yet") != 1 {
		t.Fatalf("asked %d times, %d calls, %d lines", asked, rec.calls(), lines.count("cannot sign in yet"))
	}
	p.setSignInCode(0)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })

	// The JWT runs out while no sign-in is judged.
	p.setSignInCode(http.StatusServiceUnavailable)
	asked := len(p.callsTo(signIn))
	eventually(t, "renewals tried", func() bool { return len(p.callsTo(signIn)) >= asked+5 })
	time.Sleep(p.lifetime)
	if rec.calls() != 1 || rec.endedCount() != 0 || !exists(p.sectionFile) {
		t.Fatalf("%d calls, %d ended, copy there %v", rec.calls(), rec.endedCount(), exists(p.sectionFile))
	}
	p.setSignInCode(0)
	p.failConfigReads(0)
	eventually(t, "Run called on the link", func() bool { return rec.calls() == 2 })
}

// Over HTTPS nothing reconnects after a renewal: a read that was refused with
// the JWT before is made again with the new one, not a retry later.
func TestARenewalReadsTheSectionThatTheExpiredJWTCouldNot(t *testing.T) {
	n := newNATSAgent(t, false)
	n.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: n.httpsURL()}}
	n.lifetime = -time.Minute
	n.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	n.lifetime = time.Hour
	n.setConfig(map[string]any{"n": 1})
	n.setRenewCode(http.StatusServiceUnavailable)
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) {
		a.runRetry = time.Hour
		a.pollEvery = time.Hour
	})
	eventually(t, "a read refused", func() bool { return len(n.callsTo(configPath)) == 1 })
	time.Sleep(200 * time.Millisecond)
	if rec.calls() != 0 {
		t.Fatal("Run was called with an expired JWT")
	}
	n.setRenewCode(0)
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
}

func TestTheAdminURLIsAURL(t *testing.T) {
	for _, u := range []string{"hub.example.com", "hub.example.com:9900", "ftp://hub.example.com", "https://"} {
		res := execAgent(t, context.Background(), nil, "--config-dir", t.TempDir(), "run", "--signin", "kubernetes", "--admin-url", u)
		if res.err == nil || !strings.Contains(res.err.Error(), "--admin-url") {
			t.Errorf("%q: %v", u, res.err)
		}
	}
}

// A pod's renewal is a sign-in.
func TestARefusedSignInEndsTheOfflineRun(t *testing.T) {
	p := newSignedIn(t)
	p.lifetime = 4 * time.Second
	p.setConfig(map[string]any{"n": 1})
	p.failConfigReads(1 << 30)
	writeCopy(t, p.publicKey, p.sectionFile, map[string]any{"n": 1}, time.Now())
	rec := newProductRecorder(blockUntilDone)
	tune := func(a *app) {
		a.opts.Run = neverTwice(t, rec.run)
		a.opts.RunOffline = true
		a.offlineAfter = 100 * time.Millisecond
		// The link is not given up: its own renewal is the one refused.
		a.pollEvery = time.Hour
	}
	startAgent(t, tune, p.args...)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	p.fakeAdmin.mu.Lock()
	p.credential = "another"
	p.fakeAdmin.mu.Unlock()
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "copy removed", func() bool { return !exists(p.sectionFile) })

	// Refused at its start, it leaves no copy either.
	writeCopy(t, p.publicKey, p.sectionFile, map[string]any{"n": 1}, time.Now())
	if res := execAgent(t, context.Background(), tune, p.args...); !errors.Is(res.err, errSignInRefused) || exists(p.sectionFile) {
		t.Fatalf("a refused start: %v, copy there %v", res.err, exists(p.sectionFile))
	}
}

func TestPairingRemovesTheCopyOfTheAgentBefore(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	token := pairingTokenFor(f, f.httpsURL())
	f.pairToken = token
	dir := t.TempDir()
	writeCopy(t, f.publicKey, filepath.Join(dir, SectionFileName), map[string]any{"n": 1}, time.Now())
	if res := execAgent(t, context.Background(), nil, "--config-dir", dir, "--ca-file", pki.caFile, "pair", token); res.err != nil {
		t.Fatal(res.err)
	}
	if _, err := os.Stat(filepath.Join(dir, SectionFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the copy is still there")
	}
}

// A configuration file replaced by another agent's ends the run and takes
// the copy with it: the new agent never runs the old one's section.
func TestAnotherIdentityNeverRunsFromTheCopy(t *testing.T) {
	n, other := newNATSAgent(t, true), newNATSAgent(t, false)
	n.setConfig(map[string]any{"n": 1})
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) { a.opts.Live = true })
	eventually(t, "copy written", func() bool { return readCopyFile(n.sectionFile()).Generation == 1 })
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	other.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	eventually(t, "Run cancelled", func() bool { return rec.endedCount() == 1 })
	eventually(t, "copy removed", func() bool {
		_, err := os.Stat(n.sectionFile())
		return errors.Is(err, os.ErrNotExist)
	})
	time.Sleep(700 * time.Millisecond)
	if rec.calls() != 1 {
		t.Fatal("the other agent ran from the copy")
	}
}

// The configuration file is another agent's while no link is up: the product
// of the agent this was does not go on from the copy until one is.
func TestAnotherIdentityEndsTheOfflineRunWithoutALink(t *testing.T) {
	n, other := newNATSAgent(t, false), newNATSAgent(t, true)
	other.setConfig(map[string]any{"n": "other"})
	writeCopy(t, n.publicKey, n.sectionFile(), map[string]any{"n": "kept"}, time.Now())
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, nil)
	eventually(t, "Run called offline", func() bool { return rec.calls() == 1 })
	other.writeConfig(filepath.Join(n.dir, "blackbox-agent.json"))
	eventually(t, "Run called for the other agent", func() bool { return rec.calls() == 2 })
	if env := rec.env(1); env.Offline || env.PublicKey != other.publicKey || string(env.Config) != `{"n":"other"}` {
		t.Fatalf("offline %v, %s", env.Offline, env.Config)
	}
}

func TestALiveProductIsHandedTheLatestSection(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	read := make(chan struct{})
	got := make(chan Section, 10)
	lines := &logLines{}
	rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
		<-read
		for {
			select {
			case <-ctx.Done():
				return nil
			case s := <-env.Sections():
				env.Applied(s.Version, s.Generation)
				got <- s
			}
		}
	})
	n.start(t, rec, func(a *app) {
		a.opts.Live = true
		a.l.AttachHook(lines)
	})
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	if env := rec.env(0); env.Generation != 1 || string(env.Config) != `{"n":1}` {
		t.Fatalf("env %s generation %d", env.Config, env.Generation)
	}

	// Two changes before the product reads: the second alone is left.
	for i := 2; i <= 3; i++ {
		n.setConfig(map[string]any{"n": i})
		n.notice()
		eventually(t, "change read", func() bool { return readCopyFile(n.sectionFile()).Generation == int64(i) })
	}
	eventually(t, "both handed over", func() bool { return lines.count("handing it to the running product") == 2 })
	// The line comes before the section is on the channel, the next read
	// after it.
	reads := func() int { return len(n.callsTo("/api/v1/agents/me/config")) }
	before := reads()
	n.notice()
	eventually(t, "another read", func() bool { return reads() > before })
	// The status names what is applied, not what was delivered.
	if st := readStatusFile(t, n.dir).Section; st == nil || st.Generation != 1 {
		t.Fatalf("status before the product applied: %+v", st)
	}
	time.Sleep(200 * time.Millisecond)
	close(read)
	next := func() Section {
		t.Helper()
		select {
		case s := <-got:
			return s
		case <-time.After(10 * time.Second):
			t.Fatal("no section delivered")
			return Section{}
		}
	}
	if s := next(); string(s.Config) != `{"n":3}` || s.Generation != 3 || s.Version != versionOf(t, map[string]any{"n": 3}) {
		t.Fatalf("delivered %s generation %d", s.Config, s.Generation)
	}
	eventually(t, "status after the product applied", func() bool {
		st := readStatusFile(t, n.dir).Section
		return st != nil && st.Generation == 3
	})

	// The same bytes under a new generation are delivered too.
	n.setConfig(map[string]any{"n": 3})
	n.notice()
	if s := next(); string(s.Config) != `{"n":3}` || s.Generation != 4 {
		t.Fatalf("delivered %s generation %d", s.Config, s.Generation)
	}

	// The section goes.
	n.setConfig(nil)
	n.notice()
	if s := next(); s.Config != nil || s.Version != "" || s.Generation != 0 {
		t.Fatalf("delivered %+v", s)
	}
	select {
	case s := <-got:
		t.Fatalf("one more delivered: %s", s.Config)
	case <-time.After(300 * time.Millisecond):
	}
	if rec.calls() != 1 || rec.endedCount() != 0 {
		t.Fatalf("%d calls, %d ended", rec.calls(), rec.endedCount())
	}
}

// A Live product whose Run returned has nobody to deliver to: it is called
// again with the change.
func TestALiveProductThatReturnedIsCalledWithAChange(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	rec := newProductRecorder(func(context.Context, *Env, int) error { return nil })
	n.start(t, rec, func(a *app) { a.opts.Live = true })
	eventually(t, "Run returned", func() bool { return rec.endedCount() == 1 })
	n.setConfig(map[string]any{"n": 2})
	n.notice()
	eventually(t, "Run called again", func() bool { return rec.calls() == 2 })
	if env := rec.env(1); string(env.Config) != `{"n":2}` {
		t.Fatalf("second call %s", env.Config)
	}
}

// Without Live a change is a new call, and Sections never delivers.
func TestAProductThatIsNotLiveIsRunAgain(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	var mu sync.Mutex
	delivered := 0
	rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
		select {
		case <-env.Sections():
			mu.Lock()
			delivered++
			mu.Unlock()
		case <-ctx.Done():
		}
		return nil
	})
	n.start(t, rec, nil)
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	n.setConfig(map[string]any{"n": 2})
	n.notice()
	eventually(t, "Run called again", func() bool { return rec.calls() == 2 })
	mu.Lock()
	defer mu.Unlock()
	if delivered != 0 || rec.endedCount() != 1 || rec.env(1).Generation != 2 {
		t.Fatalf("delivered %d, ended %d, generation %d", delivered, rec.endedCount(), rec.env(1).Generation)
	}
}
