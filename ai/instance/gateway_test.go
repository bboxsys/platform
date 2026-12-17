package instance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModelGateway checks what a ModelGateway changes in an instance: it
// needs no resolver, the service resolves the gateway's credential for
// every model lookup whatever the name, the other kinds still come from
// the host's resolver, the heartbeat names the gateway and the alias, the
// host's provider map is left alone, and an unusable gateway fails New.
func TestModelGateway(t *testing.T) {
	token := func(context.Context) (string, error) { return "t", nil }
	gw := &ModelGateway{URL: "https://gateway.example.com/v1", Alias: "claude-opus-5-5", Token: token}

	inst, err := New(Options{Name: "gw_test", Dir: t.TempDir(), ModelGateway: gw})
	require.NoError(t, err, "no Credentials is fine with a gateway")
	t.Cleanup(func() { inst.Close() })
	assert.Equal(t, ai.StaticCredentials{}, inst.Options().Credentials)

	emb := &ai.Credential{Name: "emb", Provider: ai.ProviderVoyage, Bearer: "k"}
	host := map[string]ai.ProviderFactory{ai.ProviderAnthropic: func(ai.Credential) (ai.Provider, error) { return nil, nil }}
	inst2, err := New(Options{Name: "gw_test2", Dir: t.TempDir(), ModelGateway: gw, Providers: host,
		Credentials: ai.StaticCredentials{EmbeddingCredential: emb}})
	require.NoError(t, err)
	t.Cleanup(func() { inst2.Close() })
	assert.Len(t, host, 1, "the host's map is not changed")

	creds := gatewayCredentials{inner: inst2.Options().Credentials, gw: gw}
	// Any name the gateway does not offer, the old "gateway" included, is
	// the default alias.
	for _, name := range []string{"", GatewayCredentialName, "claude", "anything"} {
		c, err := creds.Model(context.Background(), "A", "U", name)
		require.NoError(t, err)
		assert.Equal(t, ai.Credential{Name: gw.Alias, ResourceType: ai.ResourceTypeModel, Provider: ai.ProviderGateway, Endpoint: gw.URL, Model: gw.Alias}, c)
	}
	got, err := creds.Embedding(context.Background(), "A", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "emb", got.Name)
	_, err = creds.Rerank(context.Background(), "A", "U", "")
	assert.ErrorIs(t, err, ai.ErrNoCredential)

	// The credential test and the model list build providers from
	// credentials a caller names or gives; the gateway's factory, which
	// sends the token, is not among theirs.
	_, ok := inst.providers[ai.ProviderGateway]
	assert.False(t, ok, "the gateway factory is the service's alone")
	// And it builds from the gateway's own credential, whatever it is
	// handed, and for no alias the gateway does not offer.
	p, err := gw.factory("", false, nil)(ai.Credential{Endpoint: "https://elsewhere.example.com/v1", Model: gw.Alias})
	require.NoError(t, err)
	assert.Equal(t, gw.Alias, p.Model())
	_, err = gw.factory("", false, nil)(ai.Credential{Endpoint: "https://elsewhere.example.com/v1", Model: "other"})
	assert.Error(t, err)

	uo := inst2.Usage().Options()
	assert.Equal(t, ai.ProviderGateway, uo.Provider)
	assert.Equal(t, gw.Alias, uo.Model)

	for _, bad := range []*ModelGateway{
		{Alias: "a", Token: token},
		{URL: gw.URL, Token: token},
		{URL: gw.URL, Alias: "a"},
		{URL: "https://gateway.example.com/", Alias: "a", Token: token},
		{URL: "https://gateway.example.com/", Offered: []GatewayAlias{{Name: "c", Type: GatewayChat}}, Token: token},
		{URL: gw.URL, Offered: []GatewayAlias{{Name: "c", Type: "embedding"}}, Token: token},
		{URL: gw.URL, Offered: []GatewayAlias{{Type: GatewayChat}}, Token: token},
	} {
		_, err := New(Options{Name: "gw_bad", Dir: t.TempDir(), ModelGateway: bad})
		assert.Error(t, err)
	}
}

// With Aliases, each is offered as its own model credential, the default
// first, and a name among them resolves to it.
func TestModelGatewayChoices(t *testing.T) {
	token := func(context.Context) (string, error) { return "t", nil }
	gw := &ModelGateway{URL: "https://gateway.example.com/v1", Alias: "claude-opus-5-5",
		Aliases: []string{"claude-sonnet-5-5", "claude-opus-5-5", "", "claude-haiku-5-5"}, Token: token}
	creds := gatewayCredentials{gw: gw}
	all, err := creds.Models(context.Background(), "A", "U")
	require.NoError(t, err)
	var names []string
	for _, c := range all {
		names = append(names, c.Name)
		assert.Equal(t, c.Name, c.Model)
		assert.Equal(t, ai.ProviderGateway, c.Provider)
		assert.Equal(t, gw.URL, c.Endpoint)
	}
	assert.Equal(t, []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}, names)
	c, err := creds.Model(context.Background(), "A", "U", "claude-haiku-5-5")
	require.NoError(t, err)
	assert.Equal(t, "claude-haiku-5-5", c.Model)

	// The factory builds for the alias it is handed, never another
	// endpoint, and refuses one it does not offer.
	f := gw.factory("", false, nil)
	p, err := f(ai.Credential{Model: "claude-haiku-5-5", Endpoint: "https://elsewhere.example.com/v1"})
	require.NoError(t, err)
	assert.Equal(t, "claude-haiku-5-5", p.Model())
	assert.Equal(t, ai.ProviderAnthropic, p.Name())
	_, err = f(ai.Credential{Model: "not-offered"})
	assert.Error(t, err)
}

// ---- Beside the vault's credentials, chat aliases ---------------------------

const (
	gatewayJWT = "platform-jwt-must-stay-with-the-gateway"
	vaultKey   = "vault-key-of-anthropic"
)

// anthropicStream is one plain Messages answer.
var anthropicStream = strings.Join([]string{
	"event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":1}}}`,
	"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from messages"}}`,
	"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}`,
	"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":3}}`,
	"event: message_stop\ndata: " + `{"type":"message_stop"}`,
}, "\n\n") + "\n\n"

// chatStream is one plain chat completions answer.
var chatStream = "data: " + `{"choices":[{"index":0,"delta":{"role":"assistant","content":"from chat"},"finish_reason":null}]}` + "\n\n" +
	"data: " + `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
	"data: " + `{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2}}` + "\n\n" +
	"data: [DONE]\n\n"

// standIn is a model API stand-in that records what it was sent: the
// gateway (both routes) or an endpoint of a vault credential.
type standIn struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	auth   []string
	keys   []string
	models []string
}

func newStandIn(t *testing.T) *standIn {
	t.Helper()
	s := &standIn{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.keys = append(s.keys, r.Header.Get("X-Api-Key"))
		s.models = append(s.models, body.Model)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, anthropicStream)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_, _ = io.WriteString(w, chatStream)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *standIn) seen() (paths, auth, keys, models []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...), append([]string(nil), s.auth...), append([]string(nil), s.keys...), append([]string(nil), s.models...)
}

// logLines captures what a logger publishes.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(data))
	return nil
}

func (l *logLines) IsConnected() bool { return true }

// PublicKey gives the lines a subject, so the logger publishes them.
func (l *logLines) PublicKey() string { return "UTESTLOGS" }

func (l *logLines) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

func (l *logLines) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// besideHarness is an instance with the default providers, a vault of
// three model credentials and a gateway of two messages aliases and two
// chat aliases, offered beside the vault's credentials.
func besideHarness(t *testing.T, gwURL, elsewhere string, mutate func(*ModelGateway)) (*harness, *logLines) {
	t.Helper()
	logs := &logLines{}
	log := logger.NewLogger("test", "ai").AttachPublisher(logs, "test", 1_000_000)
	vault := mapCreds{models: []ai.Credential{
		// The vault's default.
		{Name: "anthropic-direct", Provider: ai.ProviderAnthropic, Endpoint: elsewhere, Model: "claude-opus-5-5", Bearer: vaultKey},
		// Shadowed by the alias of the same name.
		{Name: "claude-sonnet-5-5", Provider: ai.ProviderAnthropic, Endpoint: elsewhere, Model: "claude-sonnet-5-5", Bearer: vaultKey},
		// Names the gateway as its provider and another endpoint: never offered.
		{Name: "sneaky", Provider: ai.ProviderGateway, Endpoint: elsewhere + "/v1", Model: "not-offered", Bearer: vaultKey},
		// The old credential name of the gateway: reserved.
		{Name: GatewayCredentialName, Provider: ai.ProviderAnthropic, Endpoint: elsewhere, Model: "x", Bearer: vaultKey},
	}}
	gw := &ModelGateway{
		URL:   gwURL + "/v1",
		Alias: "claude-opus-5-5",
		Offered: []GatewayAlias{
			{Name: "claude-opus-5-5", Type: GatewayMessages},
			{Name: "claude-sonnet-5-5", Type: GatewayMessages},
			{Name: "gemini-pro", Type: GatewayChat},
			{Name: "qwen-fast", Type: GatewayChat},
		},
		OfferCredentials: true,
		Token:            func(context.Context) (string, error) { return gatewayJWT, nil },
	}
	if mutate != nil {
		mutate(gw)
	}
	h := newHarness(t, func(o *Options) {
		o.Credentials = vault
		o.Providers = nil
		o.ModelGateway = gw
		o.Logger = log
	})
	return h, logs
}

func status(t *testing.T, h *harness) ai.Status {
	t.Helper()
	rr := h.do("alice", http.MethodGet, "/api/v1/ai/status", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var st ai.Status
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
	return st
}

func refNames(refs []ai.CredentialRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Name+"/"+r.Provider)
	}
	return out
}

// TestGatewayBesideCredentials: with OfferCredentials the status lists the
// gateway's aliases (provider gateway, chat ones included) and the
// vault's usable credentials, the group of the default first; the default
// is the Alias, else the vault's, else the first alias; a vault
// credential named like an alias, or "gateway", or naming the gateway as
// its provider, is not offered, with one warning per name naming only the
// name.
func TestGatewayBesideCredentials(t *testing.T) {
	gwSrv, elsewhere := newStandIn(t), newStandIn(t)

	h, logs := besideHarness(t, gwSrv.URL, elsewhere.URL, nil)
	st := status(t, h)
	require.NotNil(t, st.Model)
	assert.Equal(t, "claude-opus-5-5/gateway", st.Model.Name+"/"+st.Model.Provider, "Alias is the default")
	assert.Equal(t, []string{"claude-opus-5-5/gateway", "claude-sonnet-5-5/gateway", "gemini-pro/gateway", "qwen-fast/gateway", "anthropic-direct/anthropic"}, refNames(st.Models))
	// Each model's kind is the provider a session on it records: a
	// messages alias anthropic, a chat alias openai_compat.
	kinds := map[string]string{}
	for _, m := range st.Models {
		kinds[m.Name] = m.Kind
	}
	assert.Equal(t, map[string]string{
		"claude-opus-5-5": ai.ProviderAnthropic, "claude-sonnet-5-5": ai.ProviderAnthropic,
		"gemini-pro": ai.ProviderOpenAICompat, "qwen-fast": ai.ProviderOpenAICompat,
		"anthropic-direct": ai.ProviderAnthropic,
	}, kinds)
	status(t, h) // a second listing warns no more
	require.Eventually(t, func() bool { return logs.count("has the name of a model gateway alias") == 2 }, 2*time.Second, 10*time.Millisecond, logs.all())
	require.Eventually(t, func() bool { return logs.count("names the model gateway as its provider") == 1 }, 2*time.Second, 10*time.Millisecond)
	assert.Contains(t, logs.all(), `"name":"sneaky"`)
	assert.NotContains(t, logs.all(), vaultKey)
	assert.NotContains(t, logs.all(), elsewhere.URL)

	// No Alias: the vault's default, the vault's group first.
	h, _ = besideHarness(t, gwSrv.URL, elsewhere.URL, func(g *ModelGateway) { g.Alias = "" })
	st = status(t, h)
	assert.Equal(t, "anthropic-direct", st.Model.Name)
	assert.Equal(t, []string{"anthropic-direct/anthropic", "claude-opus-5-5/gateway", "claude-sonnet-5-5/gateway", "gemini-pro/gateway", "qwen-fast/gateway"}, refNames(st.Models))
	assert.Equal(t, "", h.inst.Usage().Options().Model, "no default is known without a caller")

	// No Alias and no usable vault credential: the first alias, a chat one.
	g := &ModelGateway{URL: gwSrv.URL + "/v1", OfferCredentials: true, Offered: []GatewayAlias{{Name: "gemini-pro", Type: GatewayChat}, {Name: "claude-opus-5-5"}},
		Token: func(context.Context) (string, error) { return gatewayJWT, nil }}
	creds := gatewayCredentials{inner: mapCreds{models: []ai.Credential{{Name: "sneaky", Provider: ai.ProviderGateway}}}, gw: g}
	c, err := creds.Model(context.Background(), "A", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "gemini-pro", c.Name)
	c, err = creds.Model(context.Background(), "A", "U", GatewayCredentialName)
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", c.Name, "an old gateway session goes on with the first messages alias")
}

// TestGatewayNamesResolve: the sessions of the gateway-only mode keep
// their alias, "gateway" goes on with the default alias, an alias wins
// over a vault credential of its name, a vault credential is the vault's,
// and one naming the gateway as its provider is never resolved as itself:
// its name reaches the gateway's default alias at the gateway's URL.
func TestGatewayNamesResolve(t *testing.T) {
	gwSrv, elsewhere := newStandIn(t), newStandIn(t)
	h, _ := besideHarness(t, gwSrv.URL, elsewhere.URL, nil)
	g := h.inst.opts.ModelGateway
	resolver := gatewayCredentials{inner: h.inst.opts.Credentials, gw: g}
	for name, want := range map[string]ai.Credential{
		"claude-opus-5-5":     {Name: "claude-opus-5-5", Provider: ai.ProviderGateway, Endpoint: g.URL},
		"claude-sonnet-5-5":   {Name: "claude-sonnet-5-5", Provider: ai.ProviderGateway, Endpoint: g.URL},
		"gemini-pro":          {Name: "gemini-pro", Provider: ai.ProviderGateway, Endpoint: g.URL},
		GatewayCredentialName: {Name: "claude-opus-5-5", Provider: ai.ProviderGateway, Endpoint: g.URL},
		"sneaky":              {Name: "claude-opus-5-5", Provider: ai.ProviderGateway, Endpoint: g.URL},
		"an-alias-removed":    {Name: "claude-opus-5-5", Provider: ai.ProviderGateway, Endpoint: g.URL},
		"anthropic-direct":    {Name: "anthropic-direct", Provider: ai.ProviderAnthropic, Endpoint: elsewhere.URL},
	} {
		c, err := resolver.Model(context.Background(), "ACCT", "alice", name)
		require.NoError(t, err, name)
		assert.Equal(t, want.Name, c.Name, name)
		assert.Equal(t, want.Provider, c.Provider, name)
		assert.Equal(t, want.Endpoint, c.Endpoint, name)
		if c.Provider == ai.ProviderGateway {
			assert.Empty(t, c.Bearer, name)
			assert.Equal(t, c.Name, c.Model, name)
		}
	}
}

// TestGatewayRunsAndSwitches runs real providers against stand-ins: a
// messages alias posts to the gateway's /v1/messages and a chat alias to
// its /v1/chat/completions, each with the gateway's token and the alias
// as the model; a vault credential goes to its own endpoint with its own
// key; the gateway's token never reaches anything but the gateway. A
// conversation switches between a vault anthropic credential and a
// messages alias, and between chat aliases, but not between the two
// kinds.
func TestGatewayRunsAndSwitches(t *testing.T) {
	gwSrv, elsewhere := newStandIn(t), newStandIn(t)
	h, _ := besideHarness(t, gwSrv.URL, elsewhere.URL, nil)

	newSession := func(cred string) ai.Session {
		t.Helper()
		rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"credential":"`+cred+`"}`)
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		var s ai.Session
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &s))
		return s
	}
	send := func(id string) string {
		t.Helper()
		rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+id+"/messages", `{"content":"hi"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		return rr.Body.String()
	}
	patch := func(id, cred string) int {
		t.Helper()
		return h.do("alice", http.MethodPatch, "/api/v1/ai/sessions/"+id, `{"credential":"`+cred+`"}`).Code
	}

	// A vault anthropic session, then switched to a messages alias.
	vs := newSession("anthropic-direct")
	assert.Equal(t, ai.ProviderAnthropic, vs.Provider)
	assert.Contains(t, send(vs.ID), "from messages")
	assert.Equal(t, http.StatusOK, patch(vs.ID, "claude-sonnet-5-5"), "vault anthropic to a messages alias")
	assert.Contains(t, send(vs.ID), "from messages")
	assert.Equal(t, http.StatusConflict, patch(vs.ID, "gemini-pro"), "anthropic to a chat alias needs a new conversation")
	assert.Equal(t, http.StatusOK, patch(vs.ID, "anthropic-direct"), "and back to the vault")
	assert.Equal(t, http.StatusNotFound, patch(vs.ID, "sneaky"), "a credential naming the gateway is not offered")
	assert.Equal(t, http.StatusNotFound, patch(vs.ID, GatewayCredentialName), "the reserved name is not offered")

	// A chat session, switched between chat aliases.
	cs := newSession("gemini-pro")
	assert.Equal(t, ai.ProviderOpenAICompat, cs.Provider)
	assert.Equal(t, "gemini-pro", cs.Model)
	assert.Contains(t, send(cs.ID), "from chat")
	assert.Equal(t, http.StatusOK, patch(cs.ID, "qwen-fast"), "chat alias to chat alias")
	assert.Contains(t, send(cs.ID), "from chat")
	assert.Equal(t, http.StatusConflict, patch(cs.ID, "claude-opus-5-5"), "chat to a messages alias needs a new conversation")

	// The gateway saw messages and chat calls with its token and the
	// aliases, and no vault key.
	paths, auth, keys, models := gwSrv.seen()
	assert.Equal(t, []string{"/v1/messages", "/v1/chat/completions", "/v1/chat/completions"}, paths)
	assert.Equal(t, []string{"claude-sonnet-5-5", "gemini-pro", "qwen-fast"}, models)
	for i := range paths {
		assert.Equal(t, "Bearer "+gatewayJWT, auth[i])
		assert.Empty(t, keys[i])
	}
	// The vault credential's endpoint saw its key, never the token.
	paths, auth, keys, _ = elsewhere.seen()
	assert.Equal(t, []string{"/v1/messages"}, paths)
	assert.Equal(t, []string{vaultKey}, keys)
	for _, a := range append(auth, keys...) {
		assert.NotContains(t, a, gatewayJWT)
	}

	// A run through a chat alias is the gateway's to price.
	require.Eventually(t, func() bool { return len(h.local.runs()) >= 4 }, 2*time.Second, 10*time.Millisecond)
	var chatRuns int
	for _, r := range h.local.runs() {
		if r.Alias == "gemini-pro" || r.Alias == "qwen-fast" {
			chatRuns++
			assert.Equal(t, ai.ProviderGateway, r.Provider)
			assert.Zero(t, r.Usage.CostMicros)
		}
	}
	assert.Equal(t, 2, chatRuns)

	// A host's own turn (a chat bot's: Turn, plain text) runs on a chat
	// alias too.
	res, err := h.inst.Service().Turn(context.Background(), ai.Caller{AccountID: "ACCT", UserID: "alice", Bearer: "tok-alice"},
		ai.TurnRequest{Model: "qwen-fast", Prompt: "hi", Plain: true})
	require.NoError(t, err)
	assert.Equal(t, "from chat", res.Text)
	_, err = h.inst.Service().Turn(context.Background(), ai.Caller{AccountID: "ACCT", UserID: "alice", Bearer: "tok-alice"},
		ai.TurnRequest{Model: "sneaky", Prompt: "hi", Plain: true})
	assert.ErrorIs(t, err, ai.ErrNoModelCredential, "a credential naming the gateway is not offered to a turn either")
	paths, _, _, models = gwSrv.seen()
	assert.Equal(t, "/v1/chat/completions", paths[len(paths)-1])
	assert.Equal(t, "qwen-fast", models[len(models)-1])
}

func (f *fakeLocal) runs() []usage.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]usage.Record(nil), f.records...)
}

// More offers the aliases it answers at each call: a host whose gateway's
// aliases change while it runs offers the new ones without a restart.
func TestModelGatewayMoreOffersLiveAliases(t *testing.T) {
	live := []GatewayAlias{}
	g := &ModelGateway{URL: "https://gateway.example.com/v1", Token: func(context.Context) (string, error) { return "t", nil },
		More: func() []GatewayAlias { return live }}
	require.NoError(t, g.validate(), "a host with More may offer nothing yet")
	_, ok := g.lookup("claude-new")
	assert.False(t, ok)
	live = []GatewayAlias{{Name: "claude-new", Type: GatewayMessages}, {Name: "embed", Type: "embedding"}, {Name: "gpt-new", Type: GatewayChat}}
	a, ok := g.lookup("claude-new")
	require.True(t, ok)
	assert.Equal(t, GatewayMessages, a.Type)
	_, ok = g.lookup("embed")
	assert.False(t, ok, "only messages and chat aliases are offered")
	names := []string{}
	for _, o := range g.offered() {
		names = append(names, o.Name)
	}
	assert.Equal(t, []string{"claude-new", "gpt-new"}, names)
	creds := gatewayCredentials{gw: g}
	c, err := creds.Model(context.Background(), "A", "u", "")
	require.NoError(t, err)
	assert.Equal(t, "claude-new", c.Model)
	live = nil
	_, err = creds.Model(context.Background(), "A", "u", "")
	assert.ErrorIs(t, err, ai.ErrNoCredential)
}
