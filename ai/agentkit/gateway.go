package agentkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/anthropic"
)

// GatewayOptions is where a model gateway (package ai/gateway) serves the
// model. URL, Alias and Token are required.
type GatewayOptions struct {
	// URL is the gateway's root, without /v1.
	URL string
	// Alias is a messages alias of the gateway.
	Alias string
	// Token answers the bearer of one request. It is called for every
	// request, retries included, so a token renewed in place is used from
	// the next request on. Its error names a setting, never a value or a
	// path; a run that ends with it says "the gateway key cannot be read".
	Token func(ctx context.Context) (string, error)
	// Client makes the requests; nil means the default. For a gateway
	// behind a private authority, one with pki.WithExtraCA's transport.
	Client *http.Client
}

// errKeyUnreadable is a Token that failed at a request.
var errKeyUnreadable = errors.New("agentkit: the gateway key cannot be read")

// GatewayProvider returns the provider of a model gateway's messages
// alias: it posts to {URL}/v1/messages with the alias as the model, caches
// the conversation, so that each turn reads what came before from the
// cache, and reads what each call cost from the answer (Result.Usage).
func GatewayProvider(o GatewayOptions) (ai.Provider, error) {
	url := strings.TrimRight(o.URL, "/")
	switch {
	case url == "":
		return nil, errors.New("agentkit: the gateway's URL is required")
	case strings.HasSuffix(url, "/v1"):
		return nil, errors.New("agentkit: the gateway's URL is its root, without /v1")
	case o.Alias == "":
		return nil, errors.New("agentkit: a gateway alias is required")
	case o.Token == nil:
		return nil, errors.New("agentkit: the gateway's token is required")
	}
	return anthropic.New(ai.Credential{
		Name:     "gateway",
		Provider: ai.ProviderGateway,
		Endpoint: url + "/v1",
		Model:    o.Alias,
	}, anthropic.Options{
		CacheConversation: true,
		GatewayCost:       true,
		HTTPClient:        o.Client,
		GatewayToken: func(ctx context.Context) (string, error) {
			token, err := o.Token(ctx)
			if err != nil {
				return "", fmt.Errorf("%w: %w", errKeyUnreadable, err)
			}
			return token, nil
		},
	})
}
