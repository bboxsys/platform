package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pairSlowly pairs with short bounds against url and answers the result and
// how long it took. The token must appear in nothing the command says.
func pairSlowly(t *testing.T, f *fakeAdmin, url string, tune func(*pairWaits)) (*runResult, string, time.Duration) {
	t.Helper()
	token := pairingTokenFor(f, url)
	f.mu.Lock()
	f.pairToken = token
	f.mu.Unlock()
	dir := filepath.Join(t.TempDir(), "conf")
	begun := time.Now()
	res := execAgent(t, context.Background(), func(a *app) {
		w := &a.pairing
		w.hostname, w.hostID, w.trust, w.request = 300*time.Millisecond, 300*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond
		w.sayAfter = 50 * time.Millisecond
		w.getHostname = func() (string, error) { return "host.example.com", nil }
		w.client = func() (*http.Client, error) { return a.httpClient(nil, "") }
		if tune != nil {
			tune(w)
		}
	}, "--config-dir", dir, "--ca-file", f.pki.caFile, "pair", token)
	took := time.Since(begun)
	said := res.out.String() + res.errOut.String()
	if res.err != nil {
		said += res.err.Error()
	}
	if strings.Contains(said, token) || strings.Contains(said, strings.TrimPrefix(token, PairingTokenPrefix)) {
		t.Fatal("the token is in what the command says")
	}
	if took > 10*time.Second {
		t.Fatalf("pairing took %s", took)
	}
	return res, filepath.Join(dir, "blackbox-agent.json"), took
}

func mustFailAt(t *testing.T, res *runResult, path, waits, fails string) {
	t.Helper()
	if !strings.Contains(res.errOut.String(), waits) {
		t.Errorf("while it waited: %q, want %q", res.errOut.String(), waits)
	}
	if res.err == nil || !strings.Contains(res.err.Error(), fails) {
		t.Errorf("the error %v does not name the step (%q)", res.err, fails)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a configuration was written: %v", err)
	}
}

// The bounds of a pairing add up to less than 30 s.
func TestPairingEndsWithinThirtySeconds(t *testing.T) {
	_, a := newCommand(Options{Name: "test-agent"})
	w := a.pairing
	if sum := w.hostname + w.hostID + w.trust + w.request; sum >= 30*time.Second || w.sayAfter >= 5*time.Second {
		t.Fatalf("pairing may take %s, and says nothing for %s", sum, w.sayAfter)
	}
	for name, d := range map[string]time.Duration{"hostname": w.hostname, "host id": w.hostID, "trust": w.trust, "request": w.request} {
		if d <= 0 {
			t.Errorf("%s has no bound", name)
		}
	}
}

// A listener that accepts and never answers: the TLS handshake gets no word.
func TestPairNamesATLSHandshakeThatIsNotAnswered(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	res, path, _ := pairSlowly(t, f, "https://"+l.Addr().String(), nil)
	mustFailAt(t, res, path, "still waiting for the TLS handshake", "while waiting for the TLS handshake of the admin server at "+l.Addr().String())
	if strings.Contains(res.err.Error(), "may be spent") {
		t.Error("the token was never sent")
	}
}

// A server that takes the request and never answers, and one that begins an
// answer and never ends it.
func TestPairNamesAnAnswerThatDoesNotCome(t *testing.T) {
	for name, c := range map[string]struct {
		begin      bool
		waits, err string
	}{
		"none":       {false, "still waiting for the answer", "while waiting for the answer of the admin server"},
		"half of it": {true, "still reading the answer", "while reading the answer of the admin server"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAdmin(t, newTestPKI(t))
			end := make(chan struct{})
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if c.begin {
					w.WriteHeader(http.StatusOK)
					w.Write([]byte("{"))
					w.(http.Flusher).Flush()
				}
				<-end
			}))
			srv.TLS = f.pki.serverTLS()
			srv.StartTLS()
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(end) })
			res, path, _ := pairSlowly(t, f, srv.URL, nil)
			mustFailAt(t, res, path, c.waits, c.err)
			if !strings.Contains(res.err.Error(), "may be spent") {
				t.Errorf("nothing is said of the token: %v", res.err)
			}
		})
	}
}

// A resolver that never answers for the admin server's name.
func TestPairNamesALookupOfTheAdminServer(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	res, path, _ := pairSlowly(t, f, "https://admin.example.com:9900", func(w *pairWaits) {
		w.client = func() (*http.Client, error) {
			// The resolver's own connection is one that is never made.
			silent := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}}
			return &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Resolver: silent}).DialContext}}, nil
		}
	})
	mustFailAt(t, res, path, "still looking up the admin server's name", "while looking up the admin server's name for admin.example.com:9900")
}

// A connection that is never made.
func TestPairNamesAConnectionThatIsNotMade(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	res, path, _ := pairSlowly(t, f, "https://admin.example.com:9900", func(w *pairWaits) {
		w.client = func() (*http.Client, error) {
			return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}}}, nil
		}
	})
	mustFailAt(t, res, path, "still connecting to the admin server", "while connecting to the admin server at admin.example.com:9900")
}

// A resolver that never answers for the host's own name, as one of a VPN that
// is away: pairing goes on with the name the host has of itself, and says so.
// A look-up that fails ends it, as before.
func TestPairGoesOnWithoutAnAnswerForItsOwnName(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	res, path, _ := pairSlowly(t, f, f.httpsURL(), func(w *pairWaits) {
		w.getHostname = func() (string, error) { <-never; return "", nil }
	})
	if res.err != nil {
		t.Fatal(res.err)
	}
	for _, want := range []string{"still asking the resolver for this host's full name", "using the name the host has of itself"} {
		if !strings.Contains(res.errOut.String(), want) {
			t.Errorf("%q lacks %q", res.errOut.String(), want)
		}
	}
	if fileMode(t, path) != 0o600 || !strings.Contains(res.out.String(), "paired as reader") {
		t.Errorf("not paired: %q", res.out.String())
	}

	res, path, _ = pairSlowly(t, f, f.httpsURL(), func(w *pairWaits) {
		w.getHostname = func() (string, error) { return "", errors.New("no such host") }
	})
	if res.err == nil || !strings.Contains(res.err.Error(), "error getting hostname: no such host") {
		t.Errorf("a look-up that fails: %v", res.err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("paired without a name")
	}
}

// The host's id and the certificate authorities are read from files, which
// can be on a file system that does not answer.
func TestPairNamesAFileThatIsNotRead(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	f := newFakeAdmin(t, newTestPKI(t))
	res, path, _ := pairSlowly(t, f, f.httpsURL(), func(w *pairWaits) {
		w.getHostID = func() (string, error) { <-never; return "", nil }
	})
	mustFailAt(t, res, path, "still reading this host's id", "while reading this host's id")
	res, path, _ = pairSlowly(t, f, f.httpsURL(), func(w *pairWaits) {
		w.client = func() (*http.Client, error) { <-never; return nil, nil }
	})
	mustFailAt(t, res, path, "still reading the certificate authorities", "while reading the certificate authorities")
}

// What is told is told before the step has ended, by the one that waits: a
// step without a bound that ends as it is told of leaves nothing behind.
func TestAStepWithoutABoundIsToldOfWhileItWaits(t *testing.T) {
	said := 0 // no lock: the race detector watches it
	for range 200 {
		v, err := bounded(context.Background(), 0, time.Millisecond, func(msg string) {
			said++
			if msg != "still writing" {
				t.Errorf("said %q", msg)
			}
		}, fixedStep("writing"), func() (int, error) { time.Sleep(time.Millisecond); return 1, nil })
		if v != 1 || err != nil {
			t.Fatalf("%d, %v", v, err)
		}
	}
	before := said
	if _, err := bounded(context.Background(), 0, time.Millisecond, func(string) { said++ }, fixedStep("writing"),
		func() (int, error) { time.Sleep(100 * time.Millisecond); return 1, nil }); err != nil || said != before+1 {
		t.Fatalf("told %d times of one step, %v", said-before, err)
	}
}

// A pairing that nothing holds says nothing of waiting.
func TestPairSaysNothingWhenNothingWaits(t *testing.T) {
	f := newFakeAdmin(t, newTestPKI(t))
	res, _, _ := pairSlowly(t, f, f.httpsURL(), func(w *pairWaits) {
		w.hostname, w.hostID, w.trust, w.request, w.sayAfter = time.Minute, time.Minute, time.Minute, time.Minute, time.Minute
	})
	if res.err != nil || res.errOut.Len() != 0 {
		t.Fatalf("%v, %q", res.err, res.errOut.String())
	}
}
