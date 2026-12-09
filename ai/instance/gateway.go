package instance

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/anthropic"
	"github.com/bboxsys/platform/logger"
)

// ModelGateway sends the assistant's model calls through the platform's
// model gateway (ai/gateway) instead of with a model credential: the
// gateway's POST /v1/messages is the Anthropic Messages API passed
// through, the model is a gateway alias of type messages, and the bearer
// is a platform identity token the gateway checks against its grants.
// The gateway holds the provider key and records each call with its cost.
//
// With it the assistant never reads a model credential: it offers one
// model credential per alias (Alias first, then Aliases), each named and
// modelled after its alias with provider ai.ProviderGateway, so a session
// can be started on any of them or switched between them. A session
// that names no offered alias (one created with a vault credential, or
// with the name "gateway" before there was a choice) goes on with Alias.
// Embedding, rerank and MCP server credentials still come from
// Options.Credentials, and the credential test still tests the vault's.
type ModelGateway struct {
	// URL is the gateway's /v1 base, for example
	// https://gateway.example.com:9930/v1; the assistant posts to
	// {URL}/messages. Required.
	URL string
	// Alias is the gateway alias of type messages the assistant names as
	// its model, named after the Claude model id it serves (for example
	// claude-opus-5-5). Required. It is the default model.
	Alias string
	// Aliases are the other messages aliases a conversation may choose
	// (the host grants the assistant's identity each of them). Optional.
	Aliases []string
	// Token returns the bearer of one request: the identity token the
	// gateway authenticates and grants. It is called for every request,
	// so a renewed token is used from the next request on. It must not
	// block for long, and its error must not carry a token. Required.
	Token func(ctx context.Context) (string, error)
	// HTTPClient sends the requests; its transport carries the TLS roots
	// the gateway's certificate is checked against. Nil uses the system
	// roots. Timeouts are the run's, through the context.
	HTTPClient *http.Client
}

// GatewayCredentialName was the Name of the gateway's one model
// credential before a conversation could choose among aliases; sessions
// that carry it go on with the default alias.
const GatewayCredentialName = "gateway"

// choices are the aliases offered, the default first, without repeats.
func (g *ModelGateway) choices() []string {
	out := []string{g.Alias}
	for _, a := range g.Aliases {
		if a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// credential is the model credential of one offered alias, or of the
// default for any other name: no bearer (the provider asks Token for one
// per request).
func (g *ModelGateway) credential(alias string) ai.Credential {
	if !slices.Contains(g.choices(), alias) {
		alias = g.Alias
	}
	return ai.Credential{
		Name:         alias,
		ResourceType: ai.ResourceTypeModel,
		Provider:     ai.ProviderGateway,
		Endpoint:     g.URL,
		Model:        alias,
	}
}

// validate names the field at fault, never its value.
func (g *ModelGateway) validate() error {
	switch {
	case g.URL == "":
		return errors.New("ModelGateway.URL is required")
	case g.Alias == "":
		return errors.New("ModelGateway.Alias is required")
	case g.Token == nil:
		return errors.New("ModelGateway.Token is required")
	}
	return nil
}

// factory is the provider factory of the gateway: the Anthropic provider
// in gateway mode (anthropic.Options.GatewayToken) with the options the
// instance gives its own anthropic factory. It builds from the gateway's
// own credential for the alias it is handed (the default for any alias
// not offered), so the token goes to the configured URL and nowhere else.
func (g *ModelGateway) factory(effort string, cacheConversation bool, l *logger.Logger) ai.ProviderFactory {
	opts := anthropic.Options{
		Effort:            effort,
		Fallbacks:         true,
		CacheConversation: cacheConversation,
		HTTPClient:        g.HTTPClient,
		GatewayToken:      g.Token,
		Logger:            l,
	}
	return func(c ai.Credential) (ai.Provider, error) {
		return anthropic.New(g.credential(c.Model), opts)
	}
}

// gatewayCredentials answers the gateway's model credential for every
// model lookup and leaves the other kinds to the host's resolver.
type gatewayCredentials struct {
	inner ai.CredentialResolver
	gw    *ModelGateway
}

var (
	_ ai.CredentialResolver = gatewayCredentials{}
	_ ai.CredentialLister   = gatewayCredentials{}
	_ ai.RerankResolver     = gatewayCredentials{}
)

// Model returns the credential of the named alias, or the default's for
// any other name: a session created with a vault credential, or before
// there was a choice, goes on through the gateway.
func (g gatewayCredentials) Model(_ context.Context, _, _, name string) (ai.Credential, error) {
	return g.gw.credential(name), nil
}

// Models returns one credential per offered alias, the default first.
func (g gatewayCredentials) Models(context.Context, string, string) ([]ai.Credential, error) {
	var out []ai.Credential
	for _, a := range g.gw.choices() {
		out = append(out, g.gw.credential(a))
	}
	return out, nil
}

func (g gatewayCredentials) Embedding(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	return g.inner.Embedding(ctx, accountID, userID, name)
}

func (g gatewayCredentials) Rerank(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	if rr, ok := g.inner.(ai.RerankResolver); ok {
		return rr.Rerank(ctx, accountID, userID, name)
	}
	return ai.Credential{}, ai.ErrNoCredential
}

func (g gatewayCredentials) MCPServers(ctx context.Context, accountID, userID string) ([]ai.Credential, error) {
	return g.inner.MCPServers(ctx, accountID, userID)
}
