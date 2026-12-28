package gateway

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const consoleKey = "sk-console-upstream-0002"

// An administrator adds an upstream with its key and an alias on it from
// the console: the key goes to the vault and never back, the alias is
// callable at once, and deleting them takes them away again.
func TestConsoleUpstreamsAndAliases(t *testing.T) {
	f := newFixture(t)
	for _, id := range []identity{f.user, f.agent, f.tenant} {
		assert.Equal(t, http.StatusForbidden, f.do(t, id, "PUT", "/api/v1/gateway/upstreams/lab", UpstreamInput{Kind: KindOpenAICompatible}, true).status)
	}

	up := UpstreamInput{Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v1", APIKey: consoleKey, TimeoutSeconds: 5}
	r := f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/lab", up, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ch CatalogChange
	r.decode(t, &ch)
	assert.Equal(t, CatalogChange{Name: "lab", Created: true}, ch)
	key, err := f.vault.Key(t.Context(), "lab")
	require.NoError(t, err)
	assert.Equal(t, consoleKey, key, "the key is imported under the upstream's name")

	var ups []UpstreamStatus
	r = f.do(t, f.admin, "GET", "/api/v1/gateway/upstreams", nil, true)
	r.decode(t, &ups)
	assert.NotContains(t, r.body, consoleKey)
	var lab *UpstreamStatus
	for i := range ups {
		if ups[i].Name == "lab" {
			lab = &ups[i]
		}
	}
	require.NotNil(t, lab)
	assert.Equal(t, SourceConsole, lab.Source)
	assert.True(t, lab.KeyPresent)
	assert.Equal(t, 5, lab.TimeoutSeconds)
	require.NotNil(t, lab.Settings)
	assert.Equal(t, "lab", lab.Settings.Credential)
	assert.Empty(t, lab.Settings.APIKey)

	al := AliasInput{Type: TypeEmbedding, Upstream: "lab", Model: "vendor/embed"}
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/aliases/embed-lab", al, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r = f.do(t, f.admin, "POST", "/v1/embeddings", map[string]any{"model": "embed-lab", "input": "one"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, "Bearer "+consoleKey, f.up.auth[len(f.up.auth)-1], "the call goes to the console upstream with its key")

	var aliases []AliasInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/aliases", nil, true).decode(t, &aliases)
	sources := map[string]string{}
	for _, a := range aliases {
		sources[a.Name] = a.Source
	}
	assert.Equal(t, SourceConsole, sources["embed-lab"])
	assert.Equal(t, SourceConfig, sources["embed"])
	assert.Equal(t, TypeEmbedding, f.gw.AliasTypes()["embed-lab"])

	// The host reads both kinds of entry whole, and changes nothing by it.
	live := f.gw.LiveConfig()
	assert.Equal(t, "vendor/embed", live.Aliases["embed-lab"].Model)
	assert.Equal(t, f.up.URL+"/v1", live.Upstreams["lab"].BaseURL)
	assert.Contains(t, live.Aliases, "embed")
	delete(live.Aliases, "embed-lab")
	assert.Contains(t, f.gw.LiveConfig().Aliases, "embed-lab")

	// A grant may name it now.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.nobody.identity, GrantInput{Aliases: []string{"embed-lab"}}, true)
	assert.Equal(t, http.StatusOK, r.status, r.body)

	// The configuration's names are its own.
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/openrouter", up, true).status)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "PUT", "/api/v1/gateway/aliases/embed", al, true).status)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "DELETE", "/api/v1/gateway/upstreams/openrouter", nil, true).status)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "DELETE", "/api/v1/gateway/aliases/embed", nil, true).status)

	// The whole is checked: an alias on no upstream, a bad kind, a bad name.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/aliases/broken", AliasInput{Type: TypeChat, Upstream: "nowhere", Model: "m"}, true)
	assert.Equal(t, http.StatusBadRequest, r.status)
	assert.Contains(t, r.body, "aliases.broken")
	assert.NotContains(t, r.body, "gateway_server.")
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/odd", UpstreamInput{Kind: "telnet", BaseURL: "https://example.com/v1"}, true)
	assert.Equal(t, http.StatusBadRequest, r.status)
	assert.Equal(t, http.StatusBadRequest, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/Bad%20Name", up, true).status)
	assert.Equal(t, http.StatusBadRequest, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/slow", UpstreamInput{Kind: KindOpenAICompatible, BaseURL: "https://example.com/v1", TimeoutSeconds: 7200}, true).status)
	_, refused := f.gw.catalog().upstreams["odd"]
	assert.False(t, refused, "a refused upstream is not applied")

	// A key under a credential of another kind is refused, the upstream kept.
	f.vault.mu.Lock()
	f.vault.types["taken"] = "other"
	f.vault.mu.Unlock()
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/other", UpstreamInput{Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v1", Credential: "taken", APIKey: "k"}, true)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Contains(t, r.body, "not an ai_upstream credential")
	assert.Equal(t, http.StatusOK, f.do(t, f.admin, "DELETE", "/api/v1/gateway/upstreams/other", nil, true).status)

	// An upstream an alias calls stays; the alias goes, then the upstream.
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/upstreams/lab", nil, true)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Contains(t, r.body, "embed-lab")
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/aliases/embed-lab", nil, true)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &ch)
	assert.True(t, ch.Deleted)
	assert.Equal(t, http.StatusNotFound, f.do(t, f.admin, "POST", "/v1/embeddings", map[string]any{"model": "embed-lab", "input": "one"}, true).status)
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/upstreams/lab", nil, true)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &ch)
	assert.True(t, ch.Deleted)
	r = f.do(t, f.admin, "DELETE", "/api/v1/gateway/upstreams/lab", nil, true)
	ch = CatalogChange{}
	r.decode(t, &ch)
	assert.False(t, ch.Deleted, "a second delete deletes nothing")
	_, err = f.vault.Key(t.Context(), "lab")
	assert.NoError(t, err, "the credential stays in the vault")
}

// A changed upstream is a new one; an unchanged one keeps its state.
func TestConsoleChangeKeepsUnchangedUpstreams(t *testing.T) {
	f := newFixture(t)
	before := f.gw.catalog().upstreams["openrouter"]
	up := UpstreamInput{Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v1"}
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/lab", up, true).status)
	assert.Same(t, before, f.gw.catalog().upstreams["openrouter"])
	first := f.gw.catalog().upstreams["lab"]
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/lab", up, true).status)
	assert.Same(t, first, f.gw.catalog().upstreams["lab"], "the same settings keep the upstream")
	up.TimeoutSeconds = 9
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/lab", up, true).status)
	assert.NotSame(t, first, f.gw.catalog().upstreams["lab"])
}

// The console's entries are read again at the next start; one whose name
// the configuration took is kept and not applied, and when the two no
// longer fit together, none is.
func TestConsoleEntriesAcrossStarts(t *testing.T) {
	var opts *Options
	path := filepath.Join(t.TempDir(), "gateway.db")
	f := newFixture(t, func(o *Options) {
		o.StorePath = path
		opts = o
	})
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/upstreams/lab", UpstreamInput{Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v1"}, true).status)
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/aliases/chat-lab", AliasInput{Type: TypeChat, Upstream: "lab", Model: "m"}, true).status)
	require.Equal(t, http.StatusOK, f.do(t, f.admin, "PUT", "/api/v1/gateway/aliases/embed-or", AliasInput{Type: TypeEmbedding, Upstream: "openrouter", Model: "m"}, true).status)
	f.http.Close()
	f.gw.Close()

	reopen := func(cfg Config) *Server {
		o := *opts
		o.Config = cfg
		gw, err := NewServer(o)
		require.NoError(t, err)
		t.Cleanup(func() { gw.Close() })
		return gw
	}

	gw := reopen(opts.Config)
	assert.Equal(t, SourceConsole, gw.catalog().aliasSource("chat-lab"))
	assert.Contains(t, gw.catalog().upstreams, "lab")
	gw.Close()

	// The configuration takes the name lab: the console's upstream is kept
	// and not applied, and its alias now calls the configured one.
	cfg := baseConfig(f.up.URL)
	cfg.Upstreams["lab"] = Upstream{Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v2"}
	gw = reopen(cfg)
	assert.Equal(t, []string{"upstream lab"}, gw.catalog().shadowed)
	assert.Equal(t, SourceConfig, gw.catalog().upstreamSource("lab"))
	assert.Equal(t, SourceConsole, gw.catalog().aliasSource("chat-lab"))
	gw.Close()

	// The configuration loses openrouter, which a console alias calls:
	// none of the console's entries applies, and the start says why.
	cfg = baseConfig(f.up.URL)
	delete(cfg.Upstreams, "openrouter")
	for name, a := range cfg.Aliases {
		if a.Upstream == "openrouter" {
			delete(cfg.Aliases, name)
		}
	}
	gw = reopen(cfg)
	c := gw.catalog()
	assert.NotContains(t, c.cfg.Aliases, "chat-lab")
	assert.NotContains(t, c.upstreams, "lab")
	assert.True(t, strings.Contains(c.problem, "aliases.embed-or"), c.problem)
}
