package gateway

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fallbackConfig has an OpenRouter-style upstream that sends the provider
// policy, a local one that sends none, and an anthropic one.
func fallbackConfig() Config {
	return Config{
		Upstreams: map[string]Upstream{
			"or":        {Kind: KindOpenAICompatible, BaseURL: "https://or.example.com/api/v1", Credential: "or"},
			"plain":     {Kind: KindOpenAICompatible, BaseURL: "https://plain.example.com/v1", ProviderPolicy: new(false)},
			"anthropic": {Kind: KindAnthropic, BaseURL: "https://api.example.com/v1", Credential: "a"},
		},
		Aliases: map[string]Alias{},
	}
}

func TestAFallbackIsHeldToTheAliasPolicy(t *testing.T) {
	// The chat pair: zdr and providers, to an alias that allows data
	// collection and names no provider.
	cfg := fallbackConfig()
	cfg.Aliases["or-chat"] = Alias{Type: TypeChat, Upstream: "or", Model: "m1", ZDR: true, Providers: []string{"deepinfra"}, Fallback: "or-loose"}
	cfg.Aliases["or-loose"] = Alias{Type: TypeChat, Upstream: "or", Model: "m2", DataCollection: DataCollectionAllow}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `gateway_server.aliases.or-chat.fallback sends a looser data policy than the alias (data_collection, zdr, providers); set fallback_policy = "account" to accept it`)

	// The embedding pair: the same keys, on an upstream that sends no
	// policy.
	cfg = fallbackConfig()
	cfg.Aliases["embed"] = Alias{Type: TypeEmbedding, Upstream: "or", Model: "e", Dimensions: 4, ZDR: true, Providers: []string{"deepinfra"}, Fallback: "embed-plain"}
	cfg.Aliases["embed-plain"] = Alias{Type: TypeEmbedding, Upstream: "plain", Model: "e", Dimensions: 4, ZDR: true, Providers: []string{"deepinfra"}}
	err = cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gateway_server.aliases.embed.fallback sends a looser data policy than the alias (provider_policy)")

	// Providers that are not a subset of the alias's.
	cfg = fallbackConfig()
	cfg.Aliases["a"] = Alias{Type: TypeRerank, Upstream: "or", Model: "r", Providers: []string{"p1", "p2"}, Fallback: "b"}
	cfg.Aliases["b"] = Alias{Type: TypeRerank, Upstream: "or", Model: "r", Providers: []string{"p2", "p3"}}
	err = cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "(providers)")

	// fallback_policy = "account" accepts each of them.
	for _, pair := range [][2]string{{"or-chat", "or-loose"}, {"embed", "embed-plain"}} {
		cfg = fallbackConfig()
		cfg.Aliases["or-chat"] = Alias{Type: TypeChat, Upstream: "or", Model: "m1", ZDR: true, Providers: []string{"deepinfra"}}
		cfg.Aliases["or-loose"] = Alias{Type: TypeChat, Upstream: "or", Model: "m2", DataCollection: DataCollectionAllow}
		cfg.Aliases["embed"] = Alias{Type: TypeEmbedding, Upstream: "or", Model: "e", Dimensions: 4, ZDR: true, Providers: []string{"deepinfra"}}
		cfg.Aliases["embed-plain"] = Alias{Type: TypeEmbedding, Upstream: "plain", Model: "e", Dimensions: 4}
		a := cfg.Aliases[pair[0]]
		a.Fallback, a.FallbackPolicy = pair[1], FallbackPolicyAccount
		cfg.Aliases[pair[0]] = a
		assert.NoError(t, cfg.Validate(), pair[0])
	}
}

func TestAFallbackAsStrictPasses(t *testing.T) {
	cfg := fallbackConfig()
	// As strict or stricter.
	cfg.Aliases["a"] = Alias{Type: TypeChat, Upstream: "or", Model: "m", Providers: []string{"p1", "p2"}, Fallback: "b"}
	cfg.Aliases["b"] = Alias{Type: TypeChat, Upstream: "or", Model: "m2", ZDR: true, Providers: []string{"p2"}}
	// An alias that allows data collection may fall back to one that
	// allows it too.
	cfg.Aliases["c"] = Alias{Type: TypeChat, Upstream: "or", Model: "m", DataCollection: DataCollectionAllow, Fallback: "d"}
	cfg.Aliases["d"] = Alias{Type: TypeChat, Upstream: "or", Model: "m", DataCollection: DataCollectionAllow}
	// An alias whose upstream sends no policy: brian init's messages pair.
	cfg.Aliases["claude-opus-5-5"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-opus-5-5", Fallback: "claude-sonnet-5-5"}
	cfg.Aliases["claude-sonnet-5-5"] = Alias{Type: TypeMessages, Upstream: "anthropic", Model: "claude-sonnet-5-5"}
	cfg.Aliases["e"] = Alias{Type: TypeChat, Upstream: "plain", Model: "m", Fallback: "c"}
	assert.NoError(t, cfg.Validate())
}

func TestFallbackPolicyKey(t *testing.T) {
	cfg := fallbackConfig()
	cfg.Aliases["a"] = Alias{Type: TypeChat, Upstream: "or", Model: "m", FallbackPolicy: FallbackPolicyAccount}
	cfg.Aliases["b"] = Alias{Type: TypeChat, Upstream: "or", Model: "m", FallbackPolicy: "anything", Fallback: "a"}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gateway_server.aliases.a.fallback_policy needs gateway_server.aliases.a.fallback")
	assert.Contains(t, err.Error(), "gateway_server.aliases.b.fallback_policy must be account")
	assert.NotContains(t, err.Error(), "anything")

	// The aliases view shows it.
	f := newFixture(t, func(o *Options) {
		o.Config.Aliases["embed-free"] = Alias{Type: TypeEmbedding, Upstream: "openrouter", Model: "mongodb/voyage-4", Dimensions: 4, DataCollection: DataCollectionAllow}
		a := o.Config.Aliases["embed"]
		a.Fallback, a.FallbackPolicy = "embed-free", FallbackPolicyAccount
		o.Config.Aliases["embed"] = a
	})
	var aliases []AliasInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/aliases", nil, true).decode(t, &aliases)
	for _, a := range aliases {
		if a.Name == "embed" {
			assert.Equal(t, FallbackPolicyAccount, a.FallbackPolicy)
			assert.Equal(t, "embed-free", a.Fallback)
		} else {
			assert.Empty(t, a.FallbackPolicy)
		}
	}

	// And ParseConfig reads it.
	parsed, unknown, err := ParseConfig(map[string]any{"aliases": map[string]any{"x": map[string]any{"fallback_policy": "account", "prices": map[string]any{"web_search": "0.01", "us_factor": "1.1"}}}})
	require.NoError(t, err)
	assert.Empty(t, unknown)
	assert.Equal(t, FallbackPolicyAccount, parsed.Aliases["x"].FallbackPolicy)
	assert.Equal(t, "0.01", parsed.Aliases["x"].Prices.WebSearch)
	assert.Equal(t, "1.1", parsed.Aliases["x"].Prices.USFactor)
}
