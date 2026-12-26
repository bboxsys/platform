package openai

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/ai"
)

func gatewayToken(context.Context) (string, error) { return "platform-jwt", nil }

// callerContext is a run's context as the service makes it.
func callerContext() context.Context {
	ctx := ai.WithCaller(context.Background(), ai.Caller{AccountID: "ACC1", UserID: "UUSER1", Bearer: "caller-jwt"})
	return ai.WithRunSession(ctx, "session-1")
}

// usageOf is a usage chunk whose usage object ends with extra.
func usageOf(extra string) string {
	return `{"choices":[],"usage":{"prompt_tokens":285,"completion_tokens":149,"prompt_tokens_details":{"cached_tokens":12}` + extra + `}}`
}

func answer(chunks ...string) reply {
	return stream(sse(append([]string{delta(`{"content":"ok"}`), finish("stop")}, chunks...)...))
}

func ask(t *testing.T, ctx context.Context, p *Provider) *ai.Turn {
	t.Helper()
	turn, err := p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("hi")}}, nil)
	require.NoError(t, err)
	return turn
}

// callerHeadersOf are the X-Gateway-* headers of a request.
func callerHeadersOf(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if strings.HasPrefix(k, "X-Gateway-") {
			out[k] = strings.Join(v, ",")
		}
	}
	return out
}

// The gateway's cost_micros is the turn's cost, whatever else the usage
// object holds, and anything but a whole number from zero up is zero
// without failing the turn.
func TestGatewayCostRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		want   int64
	}{
		{"read", []string{usageOf(`,"cost_micros":1234`)}, 1234},
		{"beside the upstream's own cost", []string{usageOf(`,"cost":0.5,"cost_micros":1234`)}, 1234},
		{"upstream's own cost alone", []string{usageOf(`,"cost":0.5`)}, 0},
		{"with the last content", []string{`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":285,"completion_tokens":149,"prompt_tokens_details":{"cached_tokens":12},"cost_micros":7}}`}, 7},
		{"running usage is not summed", []string{usageOf(`,"cost_micros":100`), usageOf(`,"cost_micros":250`)}, 250},
		{"zero", []string{usageOf(`,"cost_micros":0`)}, 0},
		{"absent", []string{usageOf("")}, 0},
		{"null", []string{usageOf(`,"cost_micros":null`)}, 0},
		{"negative", []string{usageOf(`,"cost_micros":-5`)}, 0},
		{"fraction", []string{usageOf(`,"cost_micros":12.5`)}, 0},
		{"string", []string{usageOf(`,"cost_micros":"12"`)}, 0},
		{"object", []string{usageOf(`,"cost_micros":{"usd":1}`)}, 0},
		{"too large", []string{usageOf(`,"cost_micros":99999999999999999999`)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newServer(t, answer(tc.chunks...))
			p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
			require.NoError(t, err)
			turn := ask(t, context.Background(), p)
			assert.Equal(t, ai.Usage{InputTokens: 285, OutputTokens: 149, CacheReadTokens: 12, CostMicros: tc.want}, withoutReported(turn.Usage))
			assert.Equal(t, "ok", turn.Text)
		})
	}

	t.Run("no usage at all", func(t *testing.T) {
		srv, _ := newServer(t, answer())
		p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayCost: true})
		require.NoError(t, err)
		assert.Equal(t, ai.Usage{}, ask(t, context.Background(), p).Usage)
	})
}

// Only a gateway client with GatewayCost reports and reads the cost, and
// only one with GatewayAttribution names the caller; the model check never
// does.
func TestGatewayOptionCombinations(t *testing.T) {
	const models = `{"data":[{"id":"a"}]}`
	all := map[string]string{
		ai.HeaderGatewayAccount: "ACC1",
		ai.HeaderGatewayUser:    "UUSER1",
		ai.HeaderGatewaySession: "session-1",
	}
	compat := func(c ai.Credential, o Options) (*Provider, error) { return New(c, o) }
	for _, tc := range []struct {
		name    string
		build   func(ai.Credential, Options) (*Provider, error)
		opts    Options
		bearer  string
		costed  bool
		headers map[string]string
	}{
		{"gateway, neither", compat, Options{GatewayToken: gatewayToken}, "platform-jwt", false, map[string]string{}},
		{"gateway, cost", compat, Options{GatewayToken: gatewayToken, GatewayCost: true}, "platform-jwt", true, map[string]string{}},
		{"gateway, attribution", compat, Options{GatewayToken: gatewayToken, GatewayAttribution: true}, "platform-jwt", false, all},
		{"gateway, both", compat, Options{GatewayToken: gatewayToken, GatewayCost: true, GatewayAttribution: true}, "platform-jwt", true, all},
		{"model server, neither", compat, Options{}, "key", false, map[string]string{}},
		{"model server, both", compat, Options{GatewayCost: true, GatewayAttribution: true}, "key", false, map[string]string{}},
		{"ollama, all", NewOllama, Options{GatewayToken: gatewayToken, GatewayCost: true, GatewayAttribution: true}, "key", false, map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The third turn fails: a refused request names the caller too.
			srv, cap := newServer(t,
				answer(usageOf(`,"cost_micros":1234`)),
				answer(usageOf(`,"cost_micros":1234`)),
				reply{status: 503, ctype: "application/json", body: `{"error":{"message":"busy"}}`},
				reply{status: 200, ctype: "application/json", body: models},
				// Ollama's Check also asks for the model's details.
				reply{status: 404, ctype: "text/plain", body: "none"},
			)
			p, err := tc.build(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a", Bearer: "key"}, tc.opts)
			require.NoError(t, err)
			var costed ai.GatewayCosted = p
			assert.Equal(t, tc.costed, costed.GatewayCost())

			var want int64
			if tc.costed {
				want = 1234
			}
			ctx := callerContext()
			for range 2 {
				assert.Equal(t, ai.Usage{InputTokens: 285, OutputTokens: 149, CacheReadTokens: 12, CostMicros: want}, withoutReported(ask(t, ctx, p).Usage))
			}
			_, err = p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("hi")}}, nil)
			require.ErrorContains(t, err, "503")
			_, err = p.Check(ctx)
			require.NoError(t, err)

			cap.mu.Lock()
			defer cap.mu.Unlock()
			require.GreaterOrEqual(t, len(cap.headers), 4)
			for i, h := range cap.headers {
				wantHeaders := tc.headers
				if i >= 3 {
					wantHeaders = map[string]string{}
				}
				assert.Equal(t, wantHeaders, callerHeadersOf(h), "request %d (%s)", i, cap.paths[i])
				assert.Equal(t, "Bearer "+tc.bearer, h.Get("Authorization"), "request %d", i)
				for k, v := range h {
					assert.NotContains(t, strings.Join(v, " "), "caller-jwt", "request %d header %s", i, k)
					if k != "Authorization" {
						assert.NotContains(t, strings.Join(v, " "), "platform-jwt", "request %d header %s", i, k)
					}
				}
			}
			// The options change no request body.
			assert.Equal(t, map[string]any{
				"model":          "a",
				"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
				"stream":         true,
				"stream_options": map[string]any{"include_usage": true},
				"max_tokens":     float64(DefaultMaxTokens),
			}, cap.bodies[0])
		})
	}
}

// A context that names no caller sends no caller header.
func TestGatewayAttributionWithoutCaller(t *testing.T) {
	srv, cap := newServer(t, answer())
	p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, Options{GatewayToken: gatewayToken, GatewayAttribution: true})
	require.NoError(t, err)
	ask(t, context.Background(), p)
	assert.Empty(t, callerHeadersOf(cap.headers[0]))
}
