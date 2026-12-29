package agentkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/agentkit"
	"github.com/bboxsys/platform/logger"
	"github.com/rs/zerolog"
)

func sse(events ...[2]string) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", e[0], e[1])
	}
	return b.String()
}

// toolUse is a Messages API stream of one tool_use block.
func toolUse(id, name, input string) string {
	partial, _ := json.Marshal(input)
	return sse(
		[2]string{"message_start", `{"type":"message_start","message":{"id":"msg_` + id + `","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"output_tokens":1,"cache_read_input_tokens":30}}}`},
		[2]string{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_` + id + `","name":"` + name + `","input":{}}}`},
		[2]string{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(partial) + `}}`},
		[2]string{"content_block_stop", `{"type":"content_block_stop","index":0}`},
		[2]string{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":12,"cost_micros":300}}`},
		[2]string{"message_stop", `{"type":"message_stop"}`},
	)
}

type gatewayRequest struct {
	path, auth string
	body       map[string]any
}

// fakeGateway answers each POST with the next stream. after runs once a
// request has been read, before the answer (to change the key file between
// two turns).
func fakeGateway(t *testing.T, after func(n int), streams ...string) (*httptest.Server, func() []gatewayRequest) {
	var mu sync.Mutex
	var reqs []gatewayRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		mu.Lock()
		n := len(reqs)
		reqs = append(reqs, gatewayRequest{r.URL.Path, r.Header.Get("Authorization"), body})
		mu.Unlock()
		if after != nil {
			after(n)
		}
		if n >= len(streams) {
			http.Error(w, `{"type":"error","error":{"type":"api_error","message":"no more"}}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, streams[n])
	}))
	t.Cleanup(srv.Close)
	return srv, func() []gatewayRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]gatewayRequest(nil), reqs...)
	}
}

func writeKey(t *testing.T, path, v string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// keyFrom is a Token that reads a file at each request. Its error names a
// setting.
func keyFrom(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("gateway.token_file cannot be read")
		}
		return strings.TrimSpace(string(b)), nil
	}
}

// TestARunThroughTheGatewayRereadsTheKeyAndNamesTheAlias: the gateway sees
// the bearer as it is at each request, and the alias as the model.
func TestARunThroughTheGatewayRereadsTheKeyAndNamesTheAlias(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-env-must-not-leak")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	keyFile := filepath.Join(t.TempDir(), "bearer")
	writeKey(t, keyFile, "jwt-1")
	srv, requests := fakeGateway(t, func(n int) {
		if n == 0 {
			writeKey(t, keyFile, "jwt-2") // the sidecar renews the token between two turns
		}
	},
		toolUse("1", "read_file", `{"path":"alert.json"}`),
		toolUse("2", "submit", `{"cause":"the pod runs out of memory","confidence":"high"}`),
	)

	provider, err := agentkit.GatewayProvider(agentkit.GatewayOptions{URL: srv.URL + "/", Alias: "test-alias", Token: keyFrom(keyFile)})
	if err != nil {
		t.Fatal(err)
	}
	var logs lines
	l := logger.NewLogger("unit_testing", "agentkit")
	l.SetLevel(zerolog.DebugLevel)
	l.AttachPublisher(&logs, "agentkit", 1_000_000)
	runner := &agentkit.Runner{Provider: provider, Logger: l}
	res, err := runner.Run(context.Background(), spec(t))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.StopReason != agentkit.StopSubmitted || !strings.Contains(string(res.Submitted), "out of memory") || res.Turns != 2 {
		t.Errorf("result = %+v", res)
	}
	if res.Usage.CostMicros != 600 {
		t.Errorf("cost = %d, want what the gateway answered", res.Usage.CostMicros)
	}
	if res.Usage.InputTokens != 80 || res.Usage.CacheReadTokens != 60 {
		t.Errorf("usage = %+v", res.Usage)
	}

	reqs := requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2 (no turn after the submit)", len(reqs))
	}
	for i, want := range []string{"Bearer jwt-1", "Bearer jwt-2"} {
		r := reqs[i]
		if r.auth != want {
			t.Errorf("request %d authorization = %q, want %q", i, r.auth, want)
		}
		if r.path != "/v1/messages" {
			t.Errorf("request %d path = %q", i, r.path)
		}
		if r.body["model"] != "test-alias" {
			t.Errorf("request %d model = %v", i, r.body["model"])
		}
		if _, ok := r.body["cache_control"]; !ok {
			t.Errorf("request %d has no conversation cache breakpoint", i)
		}
		var names []string
		for _, tool := range r.body["tools"].([]any) {
			names = append(names, tool.(map[string]any)["name"].(string))
		}
		if strings.Join(names, ",") != "list_files,read_file,grep,submit" {
			t.Errorf("request %d tools = %v", i, names)
		}
	}
	// The read_file result reached the model on the second request.
	msgs := reqs[1].body["messages"].([]any)
	last, _ := json.Marshal(msgs[len(msgs)-1])
	if !strings.Contains(string(last), "KubePodCrashLooping") || !strings.Contains(string(last), "tool_result") {
		t.Errorf("second request's last message = %s", last)
	}
	logs.wait(t, 4) // the start, two calls and the end
	if strings.Contains(logs.String(), "jwt-") || strings.Contains(logs.String(), keyFile) {
		t.Errorf("logs carry the key or its path:\n%s", logs.String())
	}
}

func TestAKeyFileThatGoesMissingFailsTheRunWithoutItsPath(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "bearer")
	writeKey(t, keyFile, "jwt-1")
	srv, requests := fakeGateway(t, nil, toolUse("1", "list_files", `{}`))
	provider, err := agentkit.GatewayProvider(agentkit.GatewayOptions{URL: srv.URL, Alias: "test-alias", Token: keyFrom(keyFile)})
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(keyFile)
	sp := spec(t)
	sp.Timeout = 30 * time.Second
	_, err = (&agentkit.Runner{Provider: provider}).Run(context.Background(), sp)
	if err == nil || err.Error() != "the gateway key cannot be read" {
		t.Errorf("err = %v", err)
	}
	if n := len(requests()); n != 0 {
		t.Errorf("%d requests went out without a bearer", n)
	}
}

func TestGatewayProviderNeedsAURLAnAliasAndAToken(t *testing.T) {
	token := func(context.Context) (string, error) { return "t", nil }
	for want, o := range map[string]agentkit.GatewayOptions{
		"URL is required":   {Alias: "a", Token: token},
		"without /v1":       {URL: "https://gateway.example.com/v1/", Alias: "a", Token: token},
		"alias is required": {URL: "https://gateway.example.com", Token: token},
		"token is required": {URL: "https://gateway.example.com", Alias: "a"},
	} {
		if _, err := agentkit.GatewayProvider(o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// The gateway behind a private authority: the client is the caller's.
func TestTheGatewayIsCalledWithTheClientGiven(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, toolUse("1", "submit", `{"cause":"x","confidence":"low"}`))
	}))
	defer srv.Close()
	token := func(context.Context) (string, error) { return "t", nil }
	provider, err := agentkit.GatewayProvider(agentkit.GatewayOptions{URL: srv.URL, Alias: "a", Token: token, Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := (&agentkit.Runner{Provider: provider}).Run(context.Background(), spec(t)); err != nil || res.StopReason != agentkit.StopSubmitted {
		t.Errorf("err %v, stop %q", err, res.StopReason)
	}
}
