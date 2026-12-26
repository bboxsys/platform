package anthropic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/ai"
)

// callerHeaders are the headers that name the caller to the gateway.
var callerHeaders = []string{ai.HeaderGatewayAccount, ai.HeaderGatewayUser, ai.HeaderGatewaySession}

const testBearer = "platform-jwt"

func testToken(context.Context) (string, error) { return testBearer, nil }

// callerContext is a run's context: its caller and its session.
func callerContext() context.Context {
	ctx := ai.WithCaller(context.Background(), ai.Caller{AccountID: "acct-1", UserID: "user-1", Bearer: "caller-jwt"})
	return ai.WithRunSession(ctx, "session-1")
}

// deltasStream is a text answer with one message_delta per usage object.
func deltasStream(usages ...string) string {
	events := []string{
		ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":50,"output_tokens":1}}}`),
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Fine."}}`),
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`),
	}
	for _, u := range usages {
		events = append(events, ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+u+`}`))
	}
	return sse(append(events, ev("message_stop", `{"type":"message_stop"}`))...)
}

// recorded is one request as it arrived.
type recorded struct {
	header http.Header
	body   string
}

// flakyServer answers the first fail requests with 503 and the rest with
// stream, and records each.
func flakyServer(t *testing.T, fail int, stream string) (*httptest.Server, func() []recorded) {
	t.Helper()
	var mu sync.Mutex
	var got []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, recorded{r.Header.Clone(), string(raw)})
		n := len(got)
		mu.Unlock()
		if n <= fail {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After-Ms", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			// An unanswered request's cost is never read.
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"},"usage":{"cost_micros":999}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recorded {
		mu.Lock()
		defer mu.Unlock()
		return append([]recorded(nil), got...)
	}
}

func runTurn(t *testing.T, endpoint string, opts Options) *ai.Turn {
	t.Helper()
	p, err := New(ai.Credential{Bearer: "key-1", Endpoint: endpoint + "/v1", Model: "claude-opus-5-5"}, opts)
	require.NoError(t, err)
	turn, err := p.Turn(callerContext(), ai.TurnInput{Messages: []ai.Message{p.UserMessage("hello")}}, nil)
	require.NoError(t, err)
	return turn
}

func TestGatewayCostReported(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		want bool
	}{
		{"neither", Options{}, false},
		{"cost without a token", Options{GatewayCost: true}, false},
		{"token without cost", Options{GatewayToken: testToken}, false},
		{"both", Options{GatewayToken: testToken, GatewayCost: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := New(ai.Credential{Bearer: "k", Endpoint: "https://gateway.example.com/v1", Model: "a"}, tc.opts)
			require.NoError(t, err)
			var costed ai.GatewayCosted = p
			assert.Equal(t, tc.want, costed.GatewayCost())
		})
	}
}

// TestGatewayCostRead checks which values of cost_micros are a cost, and
// that the token counts beside it are read as ever.
func TestGatewayCostRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		usages []string
		want   int64
	}{
		{"a cost", []string{`{"output_tokens":9,"cost_micros":1234}`}, 1234},
		{"a running total counts once", []string{`{"output_tokens":4,"cost_micros":500}`, `{"output_tokens":9,"cost_micros":1234}`}, 1234},
		{"zero", []string{`{"output_tokens":9,"cost_micros":0}`}, 0},
		{"absent", []string{`{"output_tokens":9}`}, 0},
		{"null", []string{`{"output_tokens":9,"cost_micros":null}`}, 0},
		{"negative", []string{`{"output_tokens":9,"cost_micros":-5}`}, 0},
		{"a fraction", []string{`{"output_tokens":9,"cost_micros":12.5}`}, 0},
		{"a string", []string{`{"output_tokens":9,"cost_micros":"1234"}`}, 0},
		{"an object", []string{`{"output_tokens":9,"cost_micros":{"usd":1}}`}, 0},
		{"too large", []string{`{"output_tokens":9,"cost_micros":99999999999999999999}`}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := flakyServer(t, 0, deltasStream(tc.usages...))
			turn := runTurn(t, srv.URL, Options{GatewayToken: testToken, GatewayCost: true})
			assert.Equal(t, ai.Usage{InputTokens: 50, OutputTokens: 9, CostMicros: tc.want}, withoutReported(turn.Usage))
			assert.Equal(t, "Fine.", turn.Text)
		})
	}
}

// TestGatewayCostIgnored checks that a cost in the answer is not read
// without both options.
func TestGatewayCostIgnored(t *testing.T) {
	for name, opts := range map[string]Options{
		"gateway without cost": {GatewayToken: testToken},
		"cost without gateway": {GatewayCost: true},
		"neither":              {},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := flakyServer(t, 0, deltasStream(`{"output_tokens":9,"cost_micros":1234}`))
			turn := runTurn(t, srv.URL, opts)
			assert.Equal(t, ai.Usage{InputTokens: 50, OutputTokens: 9}, turn.Usage)
		})
	}
}

// TestGatewayRetriedTurn checks a turn of three requests, two refused and
// one answered: the caller's headers go with each, and the cost is that of
// the one answer.
func TestGatewayRetriedTurn(t *testing.T) {
	srv, requests := flakyServer(t, 2, deltasStream(`{"output_tokens":9,"cost_micros":1234}`))
	turn := runTurn(t, srv.URL, Options{GatewayToken: testToken, GatewayCost: true, GatewayAttribution: true, Fallbacks: true})
	assert.Equal(t, int64(1234), turn.Usage.CostMicros)

	got := requests()
	require.Len(t, got, 3)
	for i, r := range got {
		assert.Equal(t, "Bearer "+testBearer, r.header.Get("Authorization"), "request %d", i)
		assert.Equal(t, []string{"acct-1"}, r.header.Values(ai.HeaderGatewayAccount), "request %d", i)
		assert.Equal(t, []string{"user-1"}, r.header.Values(ai.HeaderGatewayUser), "request %d", i)
		assert.Equal(t, []string{"session-1"}, r.header.Values(ai.HeaderGatewaySession), "request %d", i)
		for name, values := range r.header {
			for _, v := range values {
				assert.NotContains(t, v, "caller-jwt", "request %d header %s", i, name)
				if name != "Authorization" {
					assert.NotContains(t, v, testBearer, "request %d header %s", i, name)
				}
			}
		}
	}
}

// TestCallerHeadersNotSent checks that no request names the caller with
// attribution off, nor to a model's own API whatever the option says.
func TestCallerHeadersNotSent(t *testing.T) {
	for name, opts := range map[string]Options{
		"gateway without attribution": {GatewayToken: testToken, GatewayCost: true},
		"attribution without gateway": {GatewayAttribution: true, GatewayCost: true},
		"neither":                     {},
	} {
		t.Run(name, func(t *testing.T) {
			srv, requests := flakyServer(t, 1, deltasStream(`{"output_tokens":9}`))
			runTurn(t, srv.URL, opts)
			got := requests()
			require.Len(t, got, 2)
			for i, r := range got {
				for _, h := range callerHeaders {
					assert.Empty(t, r.header.Values(h), "request %d header %s", i, h)
				}
			}
		})
	}
}

// TestGatewayOptionsChangeNothingElse checks the requests byte for byte:
// the body is the same with and without the two options, the headers
// differ by the caller's alone, and without a gateway by nothing.
func TestGatewayOptionsChangeNothingElse(t *testing.T) {
	send := func(opts Options) (recorded, *ai.Turn) {
		srv, requests := flakyServer(t, 0, deltasStream(`{"output_tokens":9}`))
		turn := runTurn(t, srv.URL, opts)
		got := requests()
		require.Len(t, got, 1)
		return got[0], turn
	}
	for name, token := range map[string]func(context.Context) (string, error){"gateway": testToken, "direct": nil} {
		t.Run(name, func(t *testing.T) {
			plain, plainTurn := send(Options{GatewayToken: token})
			with, withTurn := send(Options{GatewayToken: token, GatewayCost: true, GatewayAttribution: true})
			assert.Equal(t, plain.body, with.body)
			if token != nil {
				for _, h := range callerHeaders {
					require.NotEmpty(t, with.header.Get(h))
					with.header.Del(h)
				}
			}
			assert.Equal(t, plain.header, with.header)
			assert.Equal(t, plainTurn.Usage, withTurn.Usage)
			assert.Equal(t, string(plainTurn.Message.Content), string(withTurn.Message.Content))
			assert.Equal(t, plainTurn.StopReason, withTurn.StopReason)
		})
	}
}

// TestPlainRequestPinned pins the request and the result of a provider
// with neither option, as they were before the options came: the body to
// the byte, and the headers that are the provider's to set.
func TestPlainRequestPinned(t *testing.T) {
	const body = `{"max_tokens":16000,"messages":[{"content":[{"text":"hello","type":"text"}],"role":"user"}],"model":"claude-opus-5-5","context_management":{"edits":[{"type":"compact_20260112"}]},"output_config":{"effort":"medium"},"thinking":{"display":"summarized","type":"adaptive"},"stream":true}`
	for name, opts := range map[string]Options{"gateway": {GatewayToken: testToken}, "direct": {}} {
		t.Run(name, func(t *testing.T) {
			srv, requests := flakyServer(t, 0, deltasStream(`{"output_tokens":9,"cost_micros":1234}`))
			turn := runTurn(t, srv.URL, opts)
			got := requests()
			require.Len(t, got, 1)
			assert.Equal(t, body, got[0].body)
			var names []string
			for h := range got[0].header {
				if !strings.HasPrefix(h, "X-Stainless-") {
					names = append(names, h)
				}
			}
			credential := "X-Api-Key"
			if opts.GatewayToken != nil {
				credential = "Authorization"
			}
			assert.ElementsMatch(t, []string{"Accept", "Accept-Encoding", "Anthropic-Beta", "Anthropic-Version", "Content-Length", "Content-Type", "User-Agent", credential}, names)
			assert.Equal(t, ai.Usage{InputTokens: 50, OutputTokens: 9}, turn.Usage)
			assert.Equal(t, `[{"text":"Fine.","type":"text"}]`, string(turn.Message.Content))
		})
	}
}
