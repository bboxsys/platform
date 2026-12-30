package agent

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
)

// A file kept for one service holds a token that is good there alone, and
// never the agent's JWT: over NATS, over NATS with permissions that leave
// the exchange out, and over HTTPS. It is written again when the JWT is
// renewed, which a notice has the agent do at once, and goes with the agent.
func TestABearerFileForOneServiceHoldsATokenGoodThereAlone(t *testing.T) {
	for _, way := range []string{"nats", "nats without the exchange", "https"} {
		t.Run(way, func(t *testing.T) {
			pki := newTestPKI(t)
			f := newFakeAdmin(t, pki)
			f.setAudiences("library_service", "model_gateway")
			f.credential = "projected-token"
			f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
			if way != "https" {
				f.startNATS(0, 0)
				f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
			}
			if way == "nats without the exchange" {
				f.publish = []string{"_INBOX.>", "$SRV.>", "api.library.>"}
			}
			dir, run := t.TempDir(), filepath.Join(t.TempDir(), "run")
			tokenFile := filepath.Join(t.TempDir(), "token")
			os.WriteFile(tokenFile, []byte(f.credential), 0o600)
			library, models, own := filepath.Join(run, "library"), filepath.Join(run, "models"), filepath.Join(run, "own")
			stop := startAgent(t, func(a *app) { a.bearerEvery = 20 * time.Millisecond }, "--config-dir", dir, "--ca-file", pki.caFile, "run",
				"--signin", "kubernetes", "--admin-url", f.httpsURL(), "--token-file", tokenFile,
				"--bearer-file", "library_service="+library, "--bearer-file", "model_gateway="+models, "--bearer-file", own)

			holds := func(file, audience string) string {
				t.Helper()
				token := readFile(t, file)
				claims, err := user.ValidateBoundToken(token, f.accountID)
				if err != nil || claims.Audience != audience || claims.Subject != f.publicKey || strings.ContainsAny(token, "\n ") {
					t.Fatalf("the file for %s holds %+v (%v)", audience, claims, err)
				}
				if m := fileMode(t, file); m != 0o600 {
					t.Errorf("mode %o", m)
				}
				return token
			}
			if way != "nats without the exchange" {
				eventually(t, "ready", func() bool { return checkStatus(t, dir) })
			} else {
				// Its secrets cannot be read over that link, so it is never ready.
				eventually(t, "both files", func() bool { return readFile(t, library) != "" && readFile(t, models) != "" })
			}
			first := holds(library, "library_service")
			holds(models, "model_gateway")
			if claims, err := jwt.DecodeUserClaims(readFile(t, own)); err != nil || claims.Audience != "" {
				t.Errorf("the agent's own file: %v", err)
			}
			for _, c := range f.callsTo(serviceTokenPath) {
				if want := map[bool]string{true: "nats", false: "https"}[way == "nats"]; c.transport != want {
					t.Errorf("the exchange went over %s, want %s", c.transport, want)
				}
			}
			if way == "nats" {
				// A token names its times to the second.
				time.Sleep(time.Second)
				nc := f.serverConn()
				if err := nc.Publish(user.AgentConfigSubject(f.publicKey), nil); err != nil || nc.Flush() != nil {
					t.Fatal("no notice was sent")
				}
				// A question the reconnect cuts off is asked again seconds later.
				eventuallyWithin(t, 30*time.Second, "another token after a renewal", func() bool {
					now := readFile(t, library)
					return now != "" && now != first
				})
				holds(library, "library_service")
			}

			stop()
			if left, _ := os.ReadDir(run); len(left) != 0 {
				t.Errorf("%d files after a clean stop", len(left))
			}
		})
	}
}

// An admin server that makes no tokens for one service, or not for the one
// named, leaves the file unwritten and the agent not ready: the JWT is not
// put there instead. Once it makes them the file is there, and a token it
// takes back leaves none.
func TestABearerFileIsNeverTheAgentsOwnToken(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
	dir, run := t.TempDir(), t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	file := filepath.Join(run, "library")
	// What an agent that did not stop cleanly left there is not its own.
	os.WriteFile(file, []byte("the token of another run"), 0o600)
	startAgent(t, func(a *app) { a.bearerEvery = 20 * time.Millisecond }, "--config-dir", dir, "run", "--bearer-file", "library_service="+file)
	asked := func(more int) {
		t.Helper()
		n := len(f.callsTo(serviceTokenPath))
		eventually(t, "asked again", func() bool { return len(f.callsTo(serviceTokenPath)) >= n+more })
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("a file without a token for the service: %v", err)
		}
		if left, _ := os.ReadDir(run); len(left) != 0 {
			t.Fatalf("%d files", len(left))
		}
		if checkStatus(t, dir) {
			t.Fatal("ready without the file")
		}
	}
	asked(2)
	f.setAudiences("model_gateway")
	asked(2)
	f.setAudiences("library_service")
	eventually(t, "ready", func() bool { return checkStatus(t, dir) })
	if claims, err := user.ValidateBoundToken(readFile(t, file), f.accountID); err != nil || claims.Audience != "library_service" {
		t.Fatalf("the file holds %+v (%v)", claims, err)
	}

	// The JWT is renewed, and the admin server refuses the exchange now.
	f.setAudiences()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	eventually(t, "the file is gone", func() bool { _, err := os.Stat(file); return os.IsNotExist(err) })
}

func TestParseBearerFiles(t *testing.T) {
	own, services, err := parseBearerFiles([]string{"/run/a", "library_service=/run/b", "/run/x=y", "./k=v", "model_gateway=c=d"})
	if err != nil || own != "./k=v" || len(services) != 2 || services[0].audience != "library_service" || services[0].file != "/run/b" || services[1].file != "c=d" {
		t.Errorf("%q %+v %v", own, services, err)
	}
	for _, bad := range [][]string{{"library_service="}, {"a=/run/b", "b=/run/../run/b"}, {"a=/run/b", "/run/b"}} {
		if _, _, err := parseBearerFiles(bad); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}

// api sends a service the token made for it, by the name the product gives
// it there, and never the agent's JWT where the admin server makes such
// tokens. It sends the JWT where it makes none: by its 404, or by
// permissions that leave the exchange out.
func TestAPISendsAServiceATokenMadeForIt(t *testing.T) {
	for name, c := range map[string]struct {
		audiences []string
		publish   []string
		service   string
		admin     int
		// want is the audience the service is sent, "own" for the JWT and
		// "" for nothing.
		want string
	}{
		"a token made for it":            {audiences: []string{"library_service"}, service: "library", want: "library_service"},
		"by its name on NATS":            {audiences: []string{"archive"}, service: "archive", want: "archive"},
		"permissions that name it":       {audiences: []string{"library_service"}, publish: []string{"_INBOX.>", "$SRV.>", "api.library.>", ServiceTokenSubject}, service: "library", want: "library_service"},
		"no such tokens":                 {service: "library", want: "own"},
		"permissions that leave it out":  {audiences: []string{"library_service"}, publish: []string{"_INBOX.>", "$SRV.>", "api.library.>"}, service: "library", want: "own"},
		"a service it makes no token of": {audiences: []string{"library_service"}, service: "archive"},
		"a service that takes no other":  {audiences: []string{"library_service"}, service: "queue", want: "own"},
		"an admin server that fails":     {audiences: []string{"library_service"}, service: "library", admin: http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAdmin(t, newTestPKI(t))
			f.setAudiences(c.audiences...)
			f.publish, f.exchangeCode = c.publish, c.admin
			f.startNATS(0, 0)
			f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
			probe := &headerProbe{}
			svc, err := natsapi.New(natsapi.Options{Service: c.service, Handler: probe})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Serve("", f.serverConn()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			dir := t.TempDir()
			f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
			res := execAgent(t, t.Context(), func(a *app) { a.opts.Audiences = map[string]string{"library": "library_service", "queue": ""} },
				"--config-dir", dir, "api", "GET", "/api/v1/things", "--service", c.service)
			if c.want == "" {
				if res.err == nil || !strings.Contains(res.err.Error(), "nothing was sent") || len(probe.bearer) != 0 {
					t.Fatalf("%v, %d requests", res.err, len(probe.bearer))
				}
				return
			}
			if res.err != nil {
				t.Fatal(res.err)
			}
			bearer, account, _ := probe.last()
			if account != f.accountID {
				t.Errorf("account %q", account)
			}
			claims, err := user.ValidateBoundToken(bearer, f.accountID)
			if c.want == "own" {
				if err != nil || claims.Audience != "" {
					t.Errorf("sent %+v (%v)", claims, err)
				}
				return
			}
			if err != nil || claims.Audience != c.want || claims.Subject != f.publicKey {
				t.Errorf("sent %+v (%v)", claims, err)
			}
		})
	}
}

// bearerSession is a session with a file kept for library_service, and the
// way to its admin server.
func bearerSession(t *testing.T, f *fakeAdmin) (*app, *session, *link) {
	t.Helper()
	dir := t.TempDir()
	_, a := newCommand(Options{Name: "test-agent"})
	a.configFile = filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(a.configFile)
	cfg, err := a.loadAgentConfig()
	if err != nil {
		t.Fatal(err)
	}
	s := &session{a: a, serviceBearers: []*serviceBearer{{audience: "library_service", file: filepath.Join(dir, "library")}}}
	s.set(cfg)
	l, err := s.adminOverHTTPS()
	if err != nil {
		t.Fatal(err)
	}
	return a, s, l
}

// While no token can be had the agent looks again at its own pace, however
// long that lasts.
func TestBearerFilesAreLookedAtAtAPace(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	a, s, l := bearerSession(t, f)
	// The wait after so many failures that twice of it is no duration.
	a.attemptWait, a.bearerEvery = 1<<62, 100*time.Millisecond
	var looked atomic.Int64
	own := l.token
	l.token = func() string { looked.Add(1); return own() }
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	a.keepServiceBearers(ctx, s, l)
	if n := looked.Load(); n < 2 || n > 25 {
		t.Errorf("looked %d times in a second, at one each 100 ms", n)
	}
}

// The file outlives the link its token was asked for over: a core that comes
// back and does not answer yet takes nothing from the program that reads it.
// A token that is over leaves no file, on a link or without one, and neither
// does one of another agent.
func TestABearerFileOutlivesTheLink(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	f.setAudiences("library_service")
	answers := func(code int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.exchangeCode = code
	}
	a, s, l := bearerSession(t, f)
	b := s.serviceBearers[0]
	held := func() string { return readFile(t, b.file) }
	// link is one look over a link of its own, an hour ahead or not.
	link := func(ahead time.Duration) bool {
		t.Helper()
		tokens := s.serviceTokens(l)
		now := tokens.now
		tokens.now = func() time.Time { return now().Add(ahead) }
		return a.keepServiceBearer(t.Context(), s, tokens, b)
	}
	if !link(0) || held() == "" {
		t.Fatal("no file")
	}
	first := held()
	answers(http.StatusBadGateway)
	// The agent was given another JWT meanwhile, so the token is asked for anew.
	f.mu.Lock()
	cfg := s.current()
	cfg.JWT = f.mintLocked(2 * time.Hour)
	f.mu.Unlock()
	s.set(cfg)
	link(0)
	if held() != first {
		t.Error("the file went with the link")
	}
	a.dropEndedBearers(s)
	if held() != first {
		t.Error("the file went without a link")
	}
	if link(time.Hour) || held() != "" {
		t.Error("a token that is over is in the file")
	}

	answers(0)
	if !link(0) || held() == "" {
		t.Fatal("no file once the core answers")
	}
	now := s.bearerTokens.now
	s.bearerTokens.now = func() time.Time { return now().Add(time.Hour) }
	a.dropEndedBearers(s)
	if held() != "" {
		t.Error("a token that ran out without a link is in the file")
	}

	if !link(0) || held() == "" {
		t.Fatal("no file once there is a link again")
	}
	answers(http.StatusBadGateway)
	other := newFakeAdmin(t, newTestPKI(t))
	other.writeConfig(a.configFile)
	cfg, err := a.loadAgentConfig()
	if err != nil {
		t.Fatal(err)
	}
	s.set(cfg)
	l.account = cfg.AccountID
	if link(0) || held() != "" {
		t.Error("the file holds a token of the agent this was")
	}
}
