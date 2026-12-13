package openai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/bboxsys/platform/ai"
)

// TestGatewayMode checks the provider against a stand-in for the model
// gateway: each request reaches {base}/chat/completions with the gateway
// token as the bearer and the alias as the model, the credential's own
// bearer never goes out, the token is asked for on every request so a
// renewed one is used, tools and the streamed tool call come through, and
// the provider reports ViaGateway under its own name, so a session can
// move between it and any other openai_compat credential.
func TestGatewayMode(t *testing.T) {
	srv, cap := newServer(t, stream(toolUseStream), stream(endTurnStream))
	var mu sync.Mutex
	tokens := []string{"platform-jwt-1", "platform-jwt-2"}
	calls := 0
	token := func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		tok := tokens[min(calls, len(tokens)-1)]
		calls++
		return tok, nil
	}
	cred := ai.Credential{Name: "gemini-pro", Provider: ai.ProviderGateway, Endpoint: srv.URL + "/gw/v1/", Model: "gemini-pro", Bearer: "vault-key-must-not-leak"}
	p, err := New(cred, Options{GatewayToken: token})
	if err != nil {
		t.Fatal(err)
	}
	if !p.ViaGateway() || p.Name() != ai.ProviderOpenAICompat || p.Model() != "gemini-pro" {
		t.Errorf("provider: via %v name %s model %s", p.ViaGateway(), p.Name(), p.Model())
	}
	var _ ai.GatewayRouted = p

	var events []ai.Event
	turn, err := p.Turn(context.Background(), ai.TurnInput{
		System:   "be brief",
		Messages: []ai.Message{p.UserMessage("look at thing 42")},
		Tools:    testTools(),
	}, func(e ai.Event) { events = append(events, e) })
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	if len(turn.ToolCalls) != 1 || turn.ToolCalls[0].Name != "get_thing" || string(turn.ToolCalls[0].Input) != `{"id":"42"}` || turn.StopReason != ai.StopReasonToolUse {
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
	results := p.ToolResultMessage([]ai.ToolResult{{ID: turn.ToolCalls[0].ID, Name: "get_thing", Result: ai.Result{Content: "fine"}}})
	if _, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("look at thing 42"), turn.Message, results}}, nil); err != nil {
		t.Fatalf("second turn: %v", err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if len(cap.headers) != 2 {
		t.Fatalf("requests = %d", len(cap.headers))
	}
	for i, want := range []string{"Bearer platform-jwt-1", "Bearer platform-jwt-2"} {
		if got := cap.headers[i].Get("Authorization"); got != want {
			t.Errorf("request %d bearer = %q, want %q", i, got, want)
		}
		if cap.paths[i] != "/gw/v1/chat/completions" {
			t.Errorf("request %d path = %s", i, cap.paths[i])
		}
		if m := cap.bodies[i]["model"]; m != "gemini-pro" {
			t.Errorf("request %d model = %v", i, m)
		}
		if s := cap.bodies[i]["stream"]; s != true {
			t.Errorf("request %d stream = %v", i, s)
		}
		for k, v := range cap.headers[i] {
			if strings.Contains(strings.Join(v, " "), "vault-key-must-not-leak") {
				t.Errorf("request %d header %s carries the credential's bearer", i, k)
			}
		}
	}
	if tools, _ := cap.bodies[0]["tools"].([]any); len(tools) != 2 || dig(t, tools[0], "function", "name") != "get_thing" {
		t.Errorf("tools = %v", cap.bodies[0]["tools"])
	}
	// The history of the second request carries the assistant's tool call
	// and the tool's answer, as the dialect needs.
	msgs, _ := cap.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request messages = %v", msgs)
	}
	if calls, _ := dig(t, msgs[1], "tool_calls").([]any); len(calls) != 1 || dig(t, calls[0], "id") != "dKExz4c5" {
		t.Errorf("assistant message = %v", msgs[1])
	}
	if dig(t, msgs[2], "role") != "tool" || dig(t, msgs[2], "tool_call_id") != "dKExz4c5" {
		t.Errorf("tool message = %v", msgs[2])
	}
}

// A gateway client needs an http or https /v1 base and an alias, its
// errors carry neither, and a failing or empty token stops the request
// before it is sent, without the token in the error.
func TestGatewayModeRefusals(t *testing.T) {
	token := func(context.Context) (string, error) { return "t", nil }
	for _, c := range []ai.Credential{
		{Endpoint: "", Model: "a"},
		{Endpoint: "ftp://gateway.example.com/v1", Model: "a"},
		{Endpoint: "https://gateway.example.com/", Model: "a"},
		{Endpoint: "https://user:pw@gateway.example.com/v1", Model: "a"},
		{Endpoint: "https://gateway.example.com/v1?x=secret-query", Model: "a"},
		{Endpoint: "https://gateway.example.com/v1", Model: ""},
	} {
		_, err := New(c, Options{GatewayToken: token})
		if err == nil {
			t.Errorf("%+v: accepted", c)
			continue
		}
		if strings.Contains(err.Error(), "secret-query") || strings.Contains(err.Error(), "pw@") {
			t.Errorf("error carries the endpoint: %v", err)
		}
	}

	srv, cap := newServer(t, stream(endTurnStream))
	for _, tok := range []func(context.Context) (string, error){
		func(context.Context) (string, error) { return "", errors.New("no session") },
		func(context.Context) (string, error) { return "", nil },
	} {
		p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: tok})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("hi")}}, nil); err == nil || !strings.Contains(err.Error(), "gateway token") {
			t.Errorf("turn error = %v", err)
		}
	}
	if len(cap.headers) != 0 {
		t.Errorf("%d requests went out without a token", len(cap.headers))
	}

	// Ollama ignores it, and a provider without it is not routed.
	o, err := NewOllama(ai.Credential{Endpoint: srv.URL}, Options{GatewayToken: token})
	if err != nil || o.ViaGateway() {
		t.Errorf("ollama: %v via %v", err, o.ViaGateway())
	}
	plain, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "m"}, Options{})
	if err != nil || plain.ViaGateway() {
		t.Errorf("plain: %v via %v", err, plain.ViaGateway())
	}
}

// A server's own data on a tool call (Gemini's thought signature in
// extra_content) is kept with the call and sent back with the history.
func TestToolCallExtraContentRoundTrips(t *testing.T) {
	gemini := sse(
		delta(`{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_thing","arguments":"{\"id\":\"42\"}"},"extra_content":{"google":{"thought_signature":"sig-1"}}}]}`),
		finish("tool_calls"),
	)
	srv, cap := newServer(t, stream(gemini), stream(endTurnStream))
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "m"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("q")}, Tools: testTools()}, nil)
	if err != nil || len(turn.ToolCalls) != 1 {
		t.Fatalf("turn %+v: %v", turn, err)
	}
	results := p.ToolResultMessage([]ai.ToolResult{{ID: "c1", Name: "get_thing", Result: ai.Result{Content: "ok"}}})
	if _, err := p.Turn(context.Background(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("q"), turn.Message, results}}, nil); err != nil {
		t.Fatal(err)
	}
	msgs, _ := cap.bodies[1]["messages"].([]any)
	calls, _ := dig(t, msgs[1], "tool_calls").([]any)
	if len(calls) != 1 {
		t.Fatalf("calls = %v", msgs[1])
	}
	got, _ := json.Marshal(dig(t, calls[0], "extra_content"))
	if string(got) != `{"google":{"thought_signature":"sig-1"}}` {
		t.Errorf("extra_content = %s", got)
	}
	// A call without it sends none.
	var stored []map[string]any
	_ = json.Unmarshal(p.turn("", "", []*pendingCall{{name: "x"}}, "tool_calls", ai.Usage{}).Message.Content, &stored)
	if tc := stored[0]["tool_calls"].([]any)[0].(map[string]any); tc["extra_content"] != nil {
		t.Errorf("extra_content = %v", tc["extra_content"])
	}
}
