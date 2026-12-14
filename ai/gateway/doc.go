// Package gateway is the model gateway: one service in front of the model
// APIs a platform calls, so callers name an alias instead of holding a
// provider key. It is product-free: it knows aliases, upstreams, identities
// and grants, never what the texts it relays stand for.
//
// It serves embeddings and rerank (G1), chat and Anthropic messages (G2):
//
//	POST /v1/embeddings   the OpenAI shape; model is an alias
//	POST /v1/rerank       the Cohere and Jina shape (ai/rank.Client)
//	GET  /v1/models       the aliases the caller may call
//	POST /v1/chat/completions          the OpenAI shape, streamed or whole
//	POST /v1/messages                  the Anthropic Messages API, passed through
//	POST /v1/messages/count_tokens     the same, for counting
//
// The same routes are served under /api/v1, which is what the NATS API
// bridges (service gateway_server). Administrators of the gateway's
// account read GET /api/v1/gateway/{upstreams,aliases,grants} and set
// grants with PUT and DELETE /api/v1/gateway/grants/{identity}.
//
// Callers are platform identities: the bearer is a user's, an agent's or a
// service's NATS user JWT, from Authorization or x-api-key. Without an
// X-Blackbox-AccountID header the account is the token's issuer, which
// must still be a trusted account. An account administrator may call every
// alias; anyone else needs a grant (static from the host, or stored here)
// listing it. No grant is a 403; an alias the caller may not call answers
// 404 exactly like one that does not exist.
//
// An alias names an upstream, the upstream's model, fixed parameters
// (dimensions, input_type) and a data policy (data_collection, zdr) that
// the gateway sends as OpenRouter's provider object; a caller cannot
// loosen it. Upstream keys are vault credentials of resource type
// ai_upstream in the gateway's account, read through a KeyVault on every
// call; the root admin package implements one (admin.NewGatewayKeyVault).
// An upstream whose base URL is nats://{service}/api/v1 is an
// openai_compatible API served as that natsapi service, reached on the
// gateway's own NATS connection. A bedrock or vertex upstream is a cloud
// whose APIs the gateway translates its routes to (cloud.go): Amazon
// Bedrock, signed in with an API key or SigV4, and Google Cloud Vertex AI,
// with an access token minted from a Google credentials JSON.
//
// Every call that reaches the upstream stage leaves one usage record
// (ai/usage, instance "gateway") with the identity, alias, operation,
// upstream model, tokens, cost (OpenRouter's usage.cost, else the alias's
// prices) and latency, and one log line. Neither, nor any error, carries
// a text, a query, a document, an upstream answer, a URL with its query,
// or a key. A chat or messages answer the gateway priced carries that
// same cost as usage.cost_micros (withAnswerCost): in the body, or in the
// stream's event that carries the usage (a chunk, a message_delta).
package gateway
