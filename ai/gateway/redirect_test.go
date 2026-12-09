package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redirectTarget is where an upstream's redirects point; it counts what
// reaches it, which must be nothing.
type redirectTarget struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
}

func newRedirectTarget(t *testing.T) *redirectTarget {
	t.Helper()
	tg := &redirectTarget{}
	tg.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		tg.mu.Lock()
		tg.calls++
		tg.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(tg.Close)
	return tg
}

func (tg *redirectTarget) count() int {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return tg.calls
}

// redirectTo answers every call with code and a Location on another host
// name.
func redirectTo(tg *redirectTarget, code int) func(w http.ResponseWriter, r *http.Request, n int) {
	other := strings.Replace(tg.URL, "127.0.0.1", "localhost", 1)
	return func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Location", other+"/elsewhere")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"redirect":"`+upstreamEcho+`"}`)
	}
}

func TestRedirectsAreNotFollowedOnPassThrough(t *testing.T) {
	f, ant, or := passFixture(t)
	tg := newRedirectTarget(t)
	for _, code := range []int{301, 302, 303, 307, 308} {
		ant.set(redirectTo(tg, code))
		before := ant.count()
		resp, out := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode, "messages, %d", code)
		assert.Empty(t, resp.Header.Get("Location"))
		assert.NotContains(t, out, upstreamEcho, "the redirect's body is dropped")
		assert.Equal(t, before+1, ant.count(), "a redirect does not send the call to the fallback (%d)", code)

		or.set(redirectTo(tg, code))
		resp, out = f.post(t, f.admin, "/v1/chat/completions", `{"model":"fast-cheap","messages":[{"role":"user","content":"hello"}]}`, nil)
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode, "chat, %d", code)
		assert.NotContains(t, out, upstreamEcho)
	}
	assert.Zero(t, tg.count(), "nothing reaches the redirect's target")
	f.waitUsage(t, 10)
	assert.Equal(t, "status_308", f.usage.last(t).Error)
	f.noLeak(t)
}

func TestRedirectsAreNotFollowedOnEmbeddings(t *testing.T) {
	tg := newRedirectTarget(t)
	emb := newPassStub(t)
	emb.set(redirectTo(tg, http.StatusTemporaryRedirect))
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["emb"] = Upstream{Kind: KindOpenAICompatible, BaseURL: emb.URL + "/v1", Credential: "openrouter", ProviderPolicy: new(false), Timeout: 2 * time.Second}
		o.Config.Aliases["emb-r"] = Alias{Type: TypeEmbedding, Upstream: "emb", Model: "m"}
	})
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "emb-r", "input": []string{"hello"}}, true)
	assert.Equal(t, http.StatusBadGateway, r.status, r.body)
	assert.Contains(t, r.body, "status_307")
	assert.Zero(t, tg.count())
}

func TestTheHostClientIsCopied(t *testing.T) {
	tg := newRedirectTarget(t)
	ant := newPassStub(t)
	ant.set(redirectTo(tg, http.StatusFound))
	host := &http.Client{}
	f := newFixture(t, func(o *Options) {
		o.HTTPClient = host
		o.Config.Upstreams["anthropic"] = Upstream{Kind: KindAnthropic, BaseURL: ant.URL + "/v1", Credential: "anthropic", Timeout: 2 * time.Second}
		o.Config.Aliases["claude-opus-5-5"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-opus-5-5"}
	})
	f.vault.set("anthropic", anthropicKey)
	resp, _ := f.post(t, f.admin, "/v1/messages", messagesBody, nil)
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Zero(t, tg.count())
	assert.Nil(t, host.CheckRedirect, "the host's own client is not changed")
}

func TestRedirectsAreNotFollowedOverNATS(t *testing.T) {
	connect := testNATS(t)
	var mu sync.Mutex
	reached := 0
	agent := http.NewServeMux()
	agent.HandleFunc("POST /api/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Location", "nats://other_service/api/v1/things/1")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	other := http.NewServeMux()
	other.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	for name, h := range map[string]http.Handler{"model-a1": agent, "other_service": other} {
		svc, err := natsapi.New(natsapi.Options{Service: name, Handler: h})
		require.NoError(t, err)
		require.NoError(t, svc.Serve("", connect()))
		t.Cleanup(svc.Close)
	}
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["agent"] = Upstream{Kind: KindOpenAICompatible, BaseURL: "nats://model-a1/api/v1", ProviderPolicy: new(false), Timeout: 5 * time.Second}
		o.Config.Aliases["agent-chat"] = Alias{Type: TypeChat, Upstream: "agent", Model: "local"}
	})
	mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
	require.NoError(t, err)
	f.gw.MessengerClient = mc
	resp, _ := f.post(t, f.admin, "/v1/chat/completions", `{"model":"agent-chat","messages":[{"role":"user","content":"hello"}]}`, nil)
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	mu.Lock()
	defer mu.Unlock()
	assert.Zero(t, reached, "the other service received nothing")
}

func TestVertexTokenExchangeDoesNotFollowRedirects(t *testing.T) {
	stub := newCloudStub(t)
	tg := newRedirectTarget(t)
	// The token endpoint redirects; the exchange must stop there.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(tg.URL, "127.0.0.1", "localhost", 1)+"/token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	f := cloudFixture(t, stub)
	cred := bytes.Replace([]byte(stub.authorizedUserJSON()), []byte(stub.URL+"/token"), []byte(redirector.URL+"/token"), 1)
	f.vault.set("vertex", string(cred))
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "gecko-embed", "input": []string{"one"}}, false)
	assert.Equal(t, http.StatusBadGateway, r.status, r.body)
	assert.Zero(t, tg.count())
}
