package instance

import (
	"context"
	"testing"

	"github.com/bboxsys/platform/ai"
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

	creds := gatewayCredentials{inner: inst2.Options().Credentials, model: gw.credential()}
	for _, name := range []string{"", "claude", "anything"} {
		c, err := creds.Model(context.Background(), "A", "U", name)
		require.NoError(t, err)
		assert.Equal(t, ai.Credential{Name: GatewayCredentialName, ResourceType: ai.ResourceTypeModel, Provider: ai.ProviderGateway, Endpoint: gw.URL, Model: gw.Alias}, c)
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
	// And it builds from the gateway's own credential, whatever it is handed.
	p, err := gw.factory("", nil)(ai.Credential{Endpoint: "https://elsewhere.example.com/v1", Model: "other"})
	require.NoError(t, err)
	assert.Equal(t, gw.Alias, p.Model())

	uo := inst2.Usage().Options()
	assert.Equal(t, ai.ProviderGateway, uo.Provider)
	assert.Equal(t, gw.Alias, uo.Model)

	for _, bad := range []*ModelGateway{
		{Alias: "a", Token: token},
		{URL: gw.URL, Token: token},
		{URL: gw.URL, Alias: "a"},
		{URL: "https://gateway.example.com/", Alias: "a", Token: token},
	} {
		_, err := New(Options{Name: "gw_bad", Dir: t.TempDir(), ModelGateway: bad})
		assert.Error(t, err)
	}
}
