package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testNATS starts an in-process NATS server and returns a way to connect
// to it.
func testNATS(t *testing.T) func() *nats.Conn {
	t.Helper()
	ns, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	require.NoError(t, err)
	go ns.Start()
	require.True(t, ns.ReadyForConnections(5*time.Second))
	t.Cleanup(ns.Shutdown)
	return func() *nats.Conn {
		nc, err := nats.Connect(ns.ClientURL())
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
}

// natsLLM is an OpenAI-compatible server served as the natsapi service
// local_llm, as an agent on a host the gateway cannot dial would serve it.
// The model a call names says how it answers.
type natsLLM struct {
	mu    sync.Mutex
	calls []seen
	// release lets the second half of a streamed answer go.
	release chan struct{}
	// stop ends every wait at the end of the test.
	stop chan struct{}
}

const natsLLMService = "local_llm"

func newNATSLLM(t *testing.T, nc *nats.Conn) *natsLLM {
	t.Helper()
	l := &natsLLM{release: make(chan struct{}), stop: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/chat/completions", l.chat)
	mux.HandleFunc("POST /api/v1/embeddings", l.embeddings)
	mux.HandleFunc("GET /api/v1/models", func(w http.ResponseWriter, r *http.Request) {
		l.record(r, nil)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"qwen3-local","object":"model"}]}`)
	})
	svc, err := natsapi.New(natsapi.Options{Service: natsLLMService, Handler: mux})
	require.NoError(t, err)
	require.NoError(t, svc.Serve("", nc))
	t.Cleanup(func() {
		close(l.stop)
		svc.Close()
	})
	return l
}

func (l *natsLLM) record(r *http.Request, body []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, seen{path: r.URL.Path, header: r.Header.Clone(), body: body})
}

func (l *natsLLM) count(path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.calls {
		if c.path == path {
			n++
		}
	}
	return n
}

func (l *natsLLM) last() seen {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls[len(l.calls)-1]
}

// wait blocks for d, or until the test ends.
func (l *natsLLM) wait(d time.Duration) {
	select {
	case <-time.After(d):
	case <-l.stop:
	}
}

func (l *natsLLM) chat(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	l.record(r, raw)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &req)
	flush := func() { w.(http.Flusher).Flush() }
	usage := `{"prompt_tokens":11,"completion_tokens":4}`
	switch req.Model {
	case "slow-first":
		// Longer than the upstream's timeout before anything is sent.
		l.wait(2 * time.Second)
	case "slow-gap":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		flush()
		l.wait(2 * time.Second)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		return
	}
	if !req.Stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"Hello"}}],"usage":%s}`, req.Model, usage)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}],\"usage\":null}\n\n")
	flush()
	select {
	case <-l.release:
	case <-l.stop:
		return
	case <-time.After(10 * time.Second):
	}
	_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}],\"usage\":null}\n\n")
	_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":"+usage+"}\n\n")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func (l *natsLLM) embeddings(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	l.record(r, raw)
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &req)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5,0.25]}],"model":%q,"usage":{"prompt_tokens":3,"total_tokens":3}}`, req.Model)
}

// natsFixture is the gateway with upstreams over NATS, its messenger on an
// in-process NATS server where local_llm is served, and one HTTPS chat
// upstream as a fallback. connected false leaves the gateway without a
// NATS connection.
func natsFixture(t *testing.T, connected bool) (*fixture, *natsLLM, *passStub) {
	t.Helper()
	connect := testNATS(t)
	llm := newNATSLLM(t, connect())
	httpChat := newPassStub(t)
	httpChat.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"h1","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	})
	base := "nats://" + natsLLMService + "/api/v1"
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["llm"] = Upstream{Kind: KindOpenAICompatible, BaseURL: base, ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Upstreams["llm-slow"] = Upstream{Kind: KindOpenAICompatible, BaseURL: base + "/", ProviderPolicy: new(false), Timeout: 300 * time.Millisecond}
		o.Config.Upstreams["absent"] = Upstream{Kind: KindOpenAICompatible, BaseURL: "nats://absent_llm/api/v1", ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Upstreams["chat-http"] = Upstream{Kind: KindOpenAICompatible, BaseURL: httpChat.URL + "/v1", ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Aliases["local-chat"] = Alias{Type: TypeChat, Upstream: "llm", Model: "qwen3-local", Fallback: "http-chat"}
		o.Config.Aliases["local-embed"] = Alias{Type: TypeEmbedding, Upstream: "llm", Model: "nomic-local"}
		o.Config.Aliases["slow-first"] = Alias{Type: TypeChat, Upstream: "llm-slow", Model: "slow-first"}
		o.Config.Aliases["slow-gap"] = Alias{Type: TypeChat, Upstream: "llm-slow", Model: "slow-gap"}
		o.Config.Aliases["absent-chat"] = Alias{Type: TypeChat, Upstream: "absent", Model: "qwen3-local", Fallback: "http-chat"}
		o.Config.Aliases["absent-only"] = Alias{Type: TypeChat, Upstream: "absent", Model: "qwen3-local"}
		o.Config.Aliases["http-chat"] = Alias{Type: TypeChat, Upstream: "chat-http", Model: "http-model"}
	})
	if connected {
		mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
		require.NoError(t, err)
		f.gw.MessengerClient = mc
	}
	return f, llm, httpChat
}

// A chat call reaches the natsapi service as nats://local_llm/api/v1/
// chat/completions, without a key or the provider object, and is recorded
// as a call to any upstream.
func TestNATSUpstreamChat(t *testing.T) {
	f, llm, _ := natsFixture(t, true)
	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"local-chat","messages":[{"role":"user","content":"`+secretQuery+`"}]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Contains(t, out, `"content":"Hello"`)

	call := llm.last()
	assert.Equal(t, "/api/v1/chat/completions", call.path)
	assert.Empty(t, call.header.Get("Authorization"), "no credential: no key")
	assert.Equal(t, natsapi.TransportNATS, call.header.Get(natsapi.HeaderTransport))
	var sent map[string]any
	require.NoError(t, json.Unmarshal(call.body, &sent))
	assert.Equal(t, "qwen3-local", sent["model"])
	assert.NotContains(t, sent, "provider", "provider_policy false: no provider object")
	assert.NotContains(t, sent, "usage")

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationChat, rec.Operation)
	assert.Equal(t, "llm", rec.Provider)
	assert.Equal(t, "local-chat", rec.Alias)
	assert.Equal(t, "qwen3-local", rec.Model)
	assert.EqualValues(t, 11, rec.Usage.InputTokens)
	assert.EqualValues(t, 4, rec.Usage.OutputTokens)
	assert.Empty(t, rec.Error)

	// Embeddings go the same way.
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "local-embed", "input": "one"}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans EmbeddingResponse
	r.decode(t, &ans)
	require.Len(t, ans.Data, 1)
	assert.Equal(t, "/api/v1/embeddings", llm.last().path)
	f.noLeak(t, out, r.body)
}

// A streamed answer reaches the caller event by event, as natsapi carries
// it, and its usage is recorded from the last chunk.
func TestNATSUpstreamStreamsChunkByChunk(t *testing.T) {
	f, llm, _ := natsFixture(t, true)
	body := `{"model":"local-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/v1/chat/completions", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.admin.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	// The first event arrives while the service still holds the rest.
	br := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		line, _ := br.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		assert.Contains(t, line, `"content":"Hel"`)
	case <-time.After(5 * time.Second):
		t.Fatal("the first event did not arrive before the rest of the answer was sent")
	}
	close(llm.release)
	rest, err := io.ReadAll(br)
	require.NoError(t, err)
	assert.Contains(t, string(rest), `"content":"lo"`)
	assert.Contains(t, string(rest), "[DONE]")

	var sent map[string]any
	require.NoError(t, json.Unmarshal(llm.last().body, &sent))
	assert.Equal(t, true, sent["stream_options"].(map[string]any)["include_usage"])

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, "llm", rec.Provider)
	assert.EqualValues(t, 11, rec.Usage.InputTokens)
	assert.EqualValues(t, 4, rec.Usage.OutputTokens)
	assert.Empty(t, rec.Error)
}

// The upstream's timeout is the wait for each message: before the first
// one it is a 504, between two of a stream a broken stream.
func TestNATSUpstreamTimeout(t *testing.T) {
	f, _, _ := natsFixture(t, true)
	tr, ok := f.gw.catalog().upstreams["llm-slow"].http.Transport.(*natsTransport)
	require.True(t, ok)
	assert.Equal(t, 300*time.Millisecond, tr.timeout)

	start := time.Now()
	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"slow-first","messages":[]}`, nil)
	assert.Equal(t, http.StatusGatewayTimeout, resp.StatusCode, out)
	assert.Less(t, time.Since(start), 1500*time.Millisecond)
	f.waitUsage(t, 1)
	assert.Equal(t, OutcomeTimeout, f.usage.last(t).Error)

	resp, out = f.post(t, f.admin, "/v1/chat/completions", `{"model":"slow-gap","stream":true,"messages":[]}`, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Contains(t, out, `"content":"Hel"`)
	assert.NotContains(t, out, "[DONE]")
	f.waitUsage(t, 2)
	assert.Equal(t, OutcomeStreamBroken, f.usage.last(t).Error)
}

// No instance of the service answering is an unreachable upstream: its
// alias's fallback answers, and without one the caller gets a 503.
func TestNATSUpstreamNoServiceFallsBack(t *testing.T) {
	f, _, httpChat := natsFixture(t, true)
	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"absent-chat","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Equal(t, 1, httpChat.count())
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, "chat-http", rec.Provider)
	assert.Equal(t, "http-chat", rec.Alias)
	assert.Contains(t, f.logs.all(), `"fallbackAfter":"`+OutcomeUnreachable+`"`)

	resp, out = f.post(t, f.admin, "/v1/chat/completions", `{"model":"absent-only","messages":[]}`, nil)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, out)
	assert.Contains(t, out, OutcomeUnreachable)
	f.waitUsage(t, 2)
	assert.Equal(t, OutcomeUnreachable, f.usage.last(t).Error)
	assert.Equal(t, OutcomeUnreachable, upstreamsOf(t, f)["absent"].LastError)
}

// Without a NATS connection every upstream over NATS is unreachable.
func TestNATSUpstreamWithoutConnection(t *testing.T) {
	f, llm, httpChat := natsFixture(t, false)
	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"local-chat","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Equal(t, 1, httpChat.count(), "the fallback answered")
	assert.Equal(t, 0, llm.count("/api/v1/chat/completions"))

	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "local-embed", "input": "one"}, false)
	assert.Equal(t, http.StatusServiceUnavailable, r.status, r.body)
}

// The upstreams view and /v1/models show an upstream over NATS as any
// other; its balance is unknown and nothing asks the service for one.
func TestNATSUpstreamInTheViews(t *testing.T) {
	f, llm, _ := natsFixture(t, true)
	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"local-chat","messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)

	ups := upstreamsOf(t, f)
	u := ups["llm"]
	assert.Equal(t, KindOpenAICompatible, u.Kind)
	assert.Equal(t, "nats://local_llm/api/v1", u.BaseURL)
	assert.Empty(t, u.Credential)
	assert.False(t, u.KeyPresent)
	assert.Empty(t, u.KeyProblem)
	assert.False(t, u.ProviderPolicy)
	assert.Equal(t, 2, u.TimeoutSeconds)
	assert.Equal(t, []string{"local-chat", "local-embed"}, u.Aliases)
	assert.Nil(t, u.Balance)
	require.Eventually(t, func() bool { return upstreamsOf(t, f)["llm"].LastOKAt != nil }, 2*time.Second, 20*time.Millisecond)
	assert.Equal(t, "nats://local_llm/api/v1", ups["llm-slow"].BaseURL, "the trailing slash goes")

	r := f.do(t, f.admin, http.MethodGet, "/v1/models", nil, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var list ModelList
	r.decode(t, &list)
	found := false
	for _, m := range list.Data {
		if m.ID == "local-chat" {
			found = true
			assert.Equal(t, TypeChat, m.Type)
			assert.Equal(t, "qwen3-local", m.Model)
		}
	}
	assert.True(t, found)
	assert.Zero(t, llm.count("/api/v1/key"), "no balance call")
	assert.Zero(t, llm.count("/api/v1/models"), "the aliases, not the service's models")
}

func TestValidateNATSBaseURL(t *testing.T) {
	ok := func(base string) Config {
		return Config{
			Upstreams: map[string]Upstream{"n": {Kind: KindOpenAICompatible, BaseURL: base}},
			Aliases:   map[string]Alias{"c": {Type: TypeChat, Upstream: "n", Model: "m"}},
		}
	}
	for _, good := range []string{"nats://local_llm/api/v1", "nats://Local-LLM_2/api/v1/"} {
		assert.NoError(t, ok(good).Validate(), good)
		assert.True(t, ok(good).Upstreams["n"].OverNATS())
	}
	assert.False(t, Upstream{BaseURL: "https://example.com/v1"}.OverNATS())

	for _, bad := range []string{
		"nats://local.llm/api/v1",      // not a natsapi service name
		"nats://local_llm:4222/api/v1", // a port is not a service
		"nats:///api/v1",               // no service
		"nats://local_llm",             // no path
		"nats://local_llm/api/v2",      // another path
		"nats://local_llm/api/v1/chat", // a longer one
		"nats://local_llm/v1",          // not under /api
		"nats://local_llm/api/v1?k=hunter2",
		"nats://user:hunter3@local_llm/api/v1",
		"nats://local_llm/api/v1#hunter4",
		"tls://local_llm/api/v1",
	} {
		err := ok(bad).Validate()
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "gateway_server.upstreams.n.base_url", bad)
		for _, secret := range []string{"hunter2", "hunter3", "hunter4", "local_llm", "local.llm"} {
			assert.NotContains(t, err.Error(), secret, bad)
		}
	}

	cfg := Config{
		Upstreams: map[string]Upstream{
			"ant":  {Kind: KindAnthropic, BaseURL: "nats://claude_llm/api/v1"},
			"bal":  {Kind: KindOpenAICompatible, BaseURL: "nats://a/api/v1", BalanceAPI: BalanceOpenRouter},
			"lim":  {Kind: KindOpenAICompatible, BaseURL: "nats://a/api/v1", MonthlyLimitUSD: "10"},
			"none": {Kind: KindOpenAICompatible, BaseURL: "nats://a/api/v1", BalanceAPI: "none"},
		},
	}
	err := cfg.Validate()
	require.Error(t, err)
	for _, want := range []string{
		"gateway_server.upstreams.ant.kind must be openai_compatible for a nats base_url",
		"gateway_server.upstreams.bal.balance_api",
		"gateway_server.upstreams.lim.monthly_limit_usd",
	} {
		assert.Contains(t, err.Error(), want)
	}
	assert.NotContains(t, err.Error(), "gateway_server.upstreams.none")
}

// headerTransport is a host's wrapper: it marks each request and hands it
// on, and counts what it carried by the service it went to.
type headerTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	seen []string
}

func (h *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.seen = append(h.seen, req.URL.Scheme+"://"+req.URL.Host+req.URL.Path)
	h.mu.Unlock()
	req = req.Clone(req.Context())
	req.Header.Set("X-Host-Signature", "signed")
	return h.next.RoundTrip(req)
}

// A host's NATSTransport wraps the calls of the upstreams over NATS, and
// of no other: what it adds reaches the natsapi service, the request names
// the service as its host, and a call over HTTPS never passes through it.
func TestNATSTransportWrapsTheUpstreamsOverNATS(t *testing.T) {
	connect := testNATS(t)
	llm := newNATSLLM(t, connect())
	httpChat := newPassStub(t)
	httpChat.set(func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("X-Host-Signature") != "" {
			t.Error("the wrapper carried a call over HTTPS")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"h1","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	})
	wrapper := &headerTransport{}
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["llm"] = Upstream{Kind: KindOpenAICompatible, BaseURL: "nats://" + natsLLMService + "/api/v1", ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Upstreams["chat-http"] = Upstream{Kind: KindOpenAICompatible, BaseURL: httpChat.URL + "/v1", ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Aliases["local-chat"] = Alias{Type: TypeChat, Upstream: "llm", Model: "qwen3-local"}
		o.Config.Aliases["http-chat"] = Alias{Type: TypeChat, Upstream: "chat-http", Model: "http-model"}
		o.NATSTransport = func(next http.RoundTripper) http.RoundTripper {
			wrapper.next = next
			return wrapper
		}
	})
	mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
	require.NoError(t, err)
	f.gw.MessengerClient = mc

	resp, out := f.post(t, f.admin, "/v1/chat/completions", `{"model":"local-chat","messages":[{"role":"user","content":"hi"}]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Equal(t, "signed", llm.last().header.Get("X-Host-Signature"))
	resp, out = f.post(t, f.admin, "/v1/chat/completions", `{"model":"http-chat","messages":[{"role":"user","content":"hi"}]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)

	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	assert.Equal(t, []string{"nats://" + natsLLMService + "/api/v1/chat/completions"}, wrapper.seen)
}
