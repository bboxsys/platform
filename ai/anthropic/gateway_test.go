package anthropic

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bboxsys/platform/ai"
)

// TestGatewayMode checks the provider against a stand-in for the model
// gateway: the request reaches {base}/messages with the gateway token as
// the bearer and the alias as the model, no API key goes out (not even one
// from the environment), the stream is read as from the API, and the
// token is asked for on every request so a renewed one is used.
func TestGatewayMode(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-env-must-not-leak")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-token-must-not-leak")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	srv, cap := newServer(t, toolUseStream, endTurnStream)
	var paths []string
	var pmu sync.Mutex
	inner := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pmu.Lock()
		paths = append(paths, r.URL.Path)
		pmu.Unlock()
		inner.ServeHTTP(w, r)
	})

	var mu sync.Mutex
	tokens := []string{"platform-jwt-1", "platform-jwt-2"}
	calls := 0
	token := func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		tok := tokens[min(calls, len(tokens)-1)]
		calls++
		return tok, nil
	}
	cred := ai.Credential{Name: "gateway", Provider: ai.ProviderGateway, Endpoint: srv.URL + "/gw/v1/", Model: "claude-opus-5-5"}
	p, err := New(cred, Options{GatewayToken: token, Fallbacks: true})
	if err != nil {
		t.Fatal(err)
	}
	if !p.ViaGateway() || p.Name() != ai.ProviderAnthropic || p.Model() != "claude-opus-5-5" {
		t.Errorf("provider: via %v name %s model %s", p.ViaGateway(), p.Name(), p.Model())
	}

	var events []ai.Event
	turn, err := p.Turn(context.Background(), ai.TurnInput{
		Messages: []ai.Message{p.UserMessage("look at thing 42")},
		Tools:    testTools(),
	}, func(e ai.Event) { events = append(events, e) })
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	if len(turn.ToolCalls) != 1 || turn.ToolCalls[0].Name != "get_thing" || turn.Usage.InputTokens != 25 {
		t.Errorf("turn = %+v", turn)
	}
	var text strings.Builder
	for _, e := range events {
		if e.Type == ai.EventText {
			text.WriteString(e.Text)
		}
	}
	if text.String() != "Let me check." {
		t.Errorf("streamed text = %q", text.String())
	}
	if _, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("again")}}, nil); err != nil {
		t.Fatalf("second turn: %v", err)
	}

	if len(cap.headers) != 2 {
		t.Fatalf("requests = %d", len(cap.headers))
	}
	for i, want := range []string{"Bearer platform-jwt-1", "Bearer platform-jwt-2"} {
		h := cap.headers[i]
		if got := h.Get("Authorization"); got != want {
			t.Errorf("request %d authorization = %q, want %q", i, got, want)
		}
		if h.Get("X-Api-Key") != "" {
			t.Errorf("request %d sent an API key", i)
		}
		if h.Get("Anthropic-Version") == "" {
			t.Errorf("request %d has no anthropic-version", i)
		}
		if !strings.Contains(h.Get("Anthropic-Beta"), "compact") {
			t.Errorf("request %d betas = %q", i, h.Get("Anthropic-Beta"))
		}
		if cap.bodies[i]["model"] != "claude-opus-5-5" || cap.bodies[i]["stream"] != true {
			t.Errorf("request %d model %v stream %v", i, cap.bodies[i]["model"], cap.bodies[i]["stream"])
		}
	}
	for _, path := range paths {
		if path != "/gw/v1/messages" {
			t.Errorf("path = %q, want /gw/v1/messages", path)
		}
	}
}

// TestGatewayModeErrors checks the endpoint rules and that a failing token
// source fails the turn with its own error, never a request without a
// bearer.
func TestGatewayModeErrors(t *testing.T) {
	ok := func(context.Context) (string, error) { return "t", nil }
	for _, endpoint := range []string{"", "gateway.example.com/v1", "ftp://gateway.example.com/v1", "https://gateway.example.com", "https://gateway.example.com/v1?x=1", "https://u:p@gateway.example.com/v1"} {
		if _, err := New(ai.Credential{Endpoint: endpoint, Model: "a"}, Options{GatewayToken: ok}); err == nil {
			t.Errorf("endpoint %q accepted", endpoint)
		} else if strings.Contains(err.Error(), "u:p") {
			t.Errorf("error carries user info: %v", err)
		}
	}
	if _, err := New(ai.Credential{Endpoint: "https://gateway.example.com/v1"}, Options{GatewayToken: ok}); err == nil {
		t.Error("a gateway credential without an alias accepted")
	}

	srv, cap := newServer(t, endTurnStream)
	failing := func(context.Context) (string, error) { return "", errors.New("no identity") }
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: failing})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("x")}}, nil); err == nil || !strings.Contains(err.Error(), "no identity") {
		t.Errorf("turn without a token: %v", err)
	}
	p2, _ := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: func(context.Context) (string, error) { return "", nil }})
	if _, err := p2.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p2.UserMessage("x")}}, nil); err == nil || !strings.Contains(err.Error(), "gateway token") {
		t.Errorf("turn with an empty token: %v", err)
	}
	if len(cap.headers) != 0 {
		t.Errorf("%d requests went out without a bearer", len(cap.headers))
	}
}
