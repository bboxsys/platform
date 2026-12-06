package instance

import (
	"context"
	"errors"
	"net/http"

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
// With it the assistant never reads a model credential: every caller
// gets the one model the alias names (Status lists it with provider
// ai.ProviderGateway and the alias as name and model), whatever
// credential a session names. Embedding, rerank and MCP server
// credentials still come from Options.Credentials, and the credential
// test still tests the vault's.
type ModelGateway struct {
	// URL is the gateway's /v1 base, for example
	// https://gateway.example.com:9930/v1; the assistant posts to
	// {URL}/messages. Required.
	URL string
	// Alias is the gateway alias of type messages the assistant names as
	// its model, named after the Claude model id it serves (for example
	// claude-opus-5-5). Required.
	Alias string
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

// GatewayCredentialName is the Name of the model credential the instance
// makes for a ModelGateway, and so the Credential of its sessions.
const GatewayCredentialName = "gateway"

// credential is the model credential of the gateway: no bearer (the
// provider asks Token for one per request).
func (g *ModelGateway) credential() ai.Credential {
	return ai.Credential{
		Name:         GatewayCredentialName,
		ResourceType: ai.ResourceTypeModel,
		Provider:     ai.ProviderGateway,
		Endpoint:     g.URL,
		Model:        g.Alias,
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
// own credential whatever credential it is handed, so the token goes to
// the configured URL and nowhere else.
func (g *ModelGateway) factory(effort string, l *logger.Logger) ai.ProviderFactory {
	opts := anthropic.Options{
		Effort:       effort,
		Fallbacks:    true,
		HTTPClient:   g.HTTPClient,
		GatewayToken: g.Token,
		Logger:       l,
	}
	return func(ai.Credential) (ai.Provider, error) {
		return anthropic.New(g.credential(), opts)
	}
}

// gatewayCredentials answers the gateway's model credential for every
// model lookup and leaves the other kinds to the host's resolver.
type gatewayCredentials struct {
	inner ai.CredentialResolver
	model ai.Credential
}

var (
	_ ai.CredentialResolver = gatewayCredentials{}
	_ ai.CredentialLister   = gatewayCredentials{}
	_ ai.RerankResolver     = gatewayCredentials{}
)

// Model returns the gateway's credential whatever the name: there is one
// model, and a session created with a vault credential before the
// gateway was configured goes on through it.
func (g gatewayCredentials) Model(context.Context, string, string, string) (ai.Credential, error) {
	return g.model, nil
}

// Models returns the gateway's credential alone.
func (g gatewayCredentials) Models(context.Context, string, string) ([]ai.Credential, error) {
	return []ai.Credential{g.model}, nil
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
