package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

// A service the hub names an audience for is sent a token made for it, over
// NATS and over HTTPS, and never the agent's JWT; a service without one is
// sent what it always was. Where no token can be had nothing is sent.
func TestAServiceWithAnAudienceIsSentATokenMadeForIt(t *testing.T) {
	for _, transport := range []string{user.TransportNATS, user.TransportHTTPS} {
		t.Run(transport, func(t *testing.T) {
			pki := newTestPKI(t)
			f := newFakeAdmin(t, pki)
			f.setAudiences("library_service")
			f.setConfig(map[string]any{"interval": "1h"})
			probe := &headerProbe{}
			srv := httptest.NewUnstartedServer(probe)
			srv.TLS = pki.serverTLS()
			srv.StartTLS()
			t.Cleanup(srv.Close)
			base := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
			if transport == user.TransportNATS {
				f.startNATS(0, 0)
				f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
				svc, err := natsapi.New(natsapi.Options{Service: "library", Handler: probe})
				if err != nil {
					t.Fatal(err)
				}
				if err := svc.Serve("", f.serverConn()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(svc.Close)
			} else {
				f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
			}
			dir := t.TempDir()
			f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
			rec := newProductRecorder(blockUntilDone)
			startAgent(t, func(a *app) { a.opts.Run = rec.run }, "--config-dir", dir, "run", "--secrets-dir", filepath.Join(dir, "secrets"))
			eventually(t, "Run called", func() bool { return rec.calls() == 1 })
			env := rec.env(0)

			c, at, err := env.ClientFor("library", base, "library_service")
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				getThrough(t, c, at+"/api/v1/things")
				bearer, account, _ := probe.last()
				claims, err := user.ValidateBoundToken(bearer, f.accountID)
				if err != nil || claims.Audience != "library_service" || claims.Subject != f.publicKey || account != f.accountID {
					t.Fatalf("the service was sent %+v (%v), account %q", claims, err, account)
				}
			}
			if asked := f.callsTo(serviceTokenPath); len(asked) != 1 || asked[0].bearer != env.Token() {
				t.Errorf("%d exchanges for three requests", len(asked))
			}

			// Without a token for it nothing is sent.
			before := len(probe.bearer)
			c, at, err = env.ClientFor("library", base, "other_service")
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Post(at+"/api/v1/things", "text/plain", strings.NewReader("a body"))
			if err == nil {
				resp.Body.Close()
				t.Error("a request without a token was sent")
			} else if strings.Contains(err.Error(), env.Token()) {
				t.Error("the error holds the JWT")
			}
			if len(probe.bearer) != before {
				t.Error("the service saw a request without a token for it")
			}

			c, at, err = env.ClientFor("library", base, "")
			if err != nil {
				t.Fatal(err)
			}
			getThrough(t, c, at+"/api/v1/things")
			if bearer, _, _ := probe.last(); bearer != env.Token() {
				t.Error("a service without an audience was not sent the JWT")
			}
		})
	}
}

func TestTheSubjectOfTheExchange(t *testing.T) {
	if got, err := natsapi.Subject(adminService, http.MethodPost, serviceTokenPath); err != nil || got != ServiceTokenSubject {
		t.Errorf("%q %v", got, err)
	}
}

// exchange is an admin server's side of serviceTokens, on a clock.
type exchange struct {
	kp     nkeys.KeyPair
	id     user.UserBase
	at     time.Time
	jwt    string
	asked  int
	status int
	err    error
	answer func(audience string) string
}

func newExchange(t *testing.T) (*exchange, *serviceTokens) {
	t.Helper()
	account, _ := nkeys.CreateAccount()
	accountID, _ := account.PublicKey()
	agent, _ := nkeys.CreateUser()
	key, _ := agent.PublicKey()
	x := &exchange{kp: account, id: user.UserBase{AccountID: accountID, PublicKey: key}, at: time.Now(), jwt: "jwt-1"}
	x.answer = func(audience string) string {
		token, err := x.id.MintBoundToken(x.kp, audience, time.Now().Add(10*time.Minute))
		if err != nil {
			t.Error(err)
		}
		return token
	}
	s := &serviceTokens{account: accountID, now: func() time.Time { return x.at }, jwt: func() string { return x.jwt }, kept: map[string]*serviceToken{},
		do: func(_ context.Context, method, path string, body io.Reader) (*http.Response, error) {
			x.asked++
			if x.err != nil {
				return nil, x.err
			}
			w := httptest.NewRecorder()
			var in struct{ Audience string }
			if method != http.MethodPost || path != serviceTokenPath || json.NewDecoder(body).Decode(&in) != nil {
				t.Errorf("%s %s", method, path)
			}
			if x.status != 0 {
				w.WriteHeader(x.status)
			} else {
				json.NewEncoder(w).Encode(map[string]string{"token": x.answer(in.Audience)})
			}
			return w.Result(), nil
		}}
	return x, s
}

func TestATokenForAServiceIsAskedForAgain(t *testing.T) {
	x, s := newExchange(t)
	get := func(audience string) string {
		t.Helper()
		token, err := s.token(t.Context(), audience)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	first := get("library_service")
	if get("library_service") != first || x.asked != 1 {
		t.Errorf("asked %d times for one token", x.asked)
	}
	if get("model_gateway") == first || x.asked != 2 {
		t.Errorf("another service: asked %d times", x.asked)
	}
	x.at = x.at.Add(6 * time.Minute)
	if get("library_service"); x.asked != 3 {
		t.Errorf("after half of its life: asked %d times", x.asked)
	}
	x.jwt = "jwt-2"
	if get("library_service"); x.asked != 4 {
		t.Errorf("after a renewal of the JWT: asked %d times", x.asked)
	}

	// The admin server is silent: what is in hand is used until shortly
	// before its end, and one question stands for those that follow at once.
	x.err = errors.New("no answer from https://admin.example.com")
	x.at = x.at.Add(6 * time.Minute)
	get("library_service")
	if get("library_service"); x.asked != 5 {
		t.Errorf("while the admin server is silent: asked %d times", x.asked)
	}
	x.at = x.at.Add(4 * time.Minute)
	if token, err := s.token(t.Context(), "library_service"); err == nil || token != "" || strings.Contains(err.Error(), "example.com") {
		t.Errorf("at its end: %v", err)
	}
	x.err = nil
	x.at = x.at.Add(2 * serviceTokenPause)
	get("library_service")

	// A refusal ends the one in hand.
	x.status = http.StatusUnauthorized
	x.at = x.at.Add(6 * time.Minute)
	if _, err := s.token(t.Context(), "library_service"); err == nil {
		t.Error("a refused exchange answered the token before")
	}
}

// What is no token for the service is never sent to it.
func TestTheAgentTakesNoAnswerThatIsNoTokenForTheService(t *testing.T) {
	x, s := newExchange(t)
	bound := x.answer
	other, _ := nkeys.CreateAccount()
	for name, answer := range map[string]func(string) string{
		"nothing":            func(string) string { return "" },
		"one of another":     func(string) string { return bound("model_gateway") },
		"one of no service":  func(string) string { tok, _ := x.id.IssueToken(x.kp, nil, time.Now().Add(time.Hour)); return tok },
		"of another account": func(a string) string { tok, _ := x.id.MintBoundToken(other, a, time.Now().Add(time.Hour)); return tok },
	} {
		x.answer = answer
		x.at = x.at.Add(2 * serviceTokenPause)
		if token, err := s.token(t.Context(), "library_service"); err == nil || token != "" {
			t.Errorf("%s was taken", name)
		}
	}
	x.answer = func(string) string { tok, _ := x.id.IssueToken(x.kp, nil, time.Now().Add(time.Hour)); return tok }
	x.at = x.at.Add(2 * serviceTokenPause)
	if token, err := s.token(t.Context(), ""); err == nil || token != "" {
		t.Error("a token of no service was taken for no name")
	}
}

// dated is token with its time of issue and its end moved by d, signed again.
func (x *exchange) dated(t *testing.T, token string, d time.Duration) string {
	t.Helper()
	parts := strings.Split(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&claims); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"iat", "exp"} {
		at, err := claims[k].(json.Number).Int64()
		if err != nil {
			t.Fatal(err)
		}
		claims[k] = at + int64(d/time.Second)
	}
	if raw, err = json.Marshal(claims); err != nil {
		t.Fatal(err)
	}
	signed := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
	sig, err := x.kp.Sign([]byte(signed))
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// An agent's host has a clock of its own: ahead of the admin server's by more
// than a token lasts, set back while a token is in hand, or gone on while the
// host slept. The agent takes the token it asked for all the same, and keeps
// none for longer than it lasts.
func TestTheClockOfAnAgentsHostIsItsOwn(t *testing.T) {
	x, s := newExchange(t)
	bound := x.answer
	x.answer = func(audience string) string { return x.dated(t, bound(audience), -time.Hour) }
	first, err := s.token(t.Context(), "library_service")
	if err != nil {
		t.Fatalf("an hour ahead: %v", err)
	}
	if again, err := s.token(t.Context(), "library_service"); err != nil || again != first || x.asked != 1 {
		t.Errorf("an hour ahead: asked %d times (%v)", x.asked, err)
	}

	x.at = x.at.Add(-time.Hour)
	if _, err := s.token(t.Context(), "library_service"); err != nil || x.asked != 2 {
		t.Errorf("after the clock was set back: asked %d times (%v)", x.asked, err)
	}
	x.at, x.err = x.at.Add(-time.Hour), errors.New("no answer")
	if token, err := s.token(t.Context(), "library_service"); err == nil || token != "" {
		t.Error("set back with a silent admin server, a token of no known age was used")
	}

	// Nor does the pause after that question last until the clock is there
	// again.
	x.at, x.err = x.at.Add(-time.Hour), nil
	if _, err := s.token(t.Context(), "library_service"); err != nil {
		t.Errorf("set back after a question without an answer: %v", err)
	}

	// The monotonic clock stands still while a host sleeps.
	if now := newServiceTokens(&link{}).now(); now != now.Round(0) {
		t.Error("the age of a token is read from the monotonic clock")
	}
}
