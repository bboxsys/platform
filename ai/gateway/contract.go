package gateway

import (
	"net/http"

	"github.com/bboxsys/platform/apicontract"
)

// newContract describes every route once, for the OpenAPI document served
// at /api/v1/openapi.json and for the query validation apicontract.Wrap
// applies: a query parameter a route does not list is a 400.
func newContract() *apicontract.Contract {
	ops := []apicontract.Operation{}
	// order is what every model route does before its alias is looked at.
	order := "The caller and its grant are checked before the body is read (401, 403). One identity has at most budget.max_in_flight calls in flight (8 by default), a gateway key counting as its owner: past it the answer is a 429 too_many_in_flight with Retry-After: 1 and X-Should-Retry: true, to be retried. A body that sends nothing for 30 s is a 408. "
	noRedirect := "An upstream redirect (3xx) is not followed: it is a 502, and no fallback is tried. "
	// onBehalf is what every model route does with the headers of
	// ai.GatewayCallerHeaders.
	onBehalf := "X-Gateway-Account, X-Gateway-User and X-Gateway-Session name whom a client that calls for its own users makes the call for: printable ASCII of at most 128 bytes, and any other value is ignored. They go into the call's log line and usage record, the session only without x-claude-code-session-id; they are the key holder's claim, grant nothing, change neither the identity charged nor the budget, and are never sent upstream. "
	for _, prefix := range modelPrefixes {
		over := "OpenAI-style clients use the /v1 base."
		suffix := ""
		if prefix == "/api/v1" {
			over = "The same route under /api/v1, which the NATS API (service gateway_server) bridges."
			suffix = "Nats"
		}
		ops = append(ops,
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/embeddings", ID: "createEmbeddings" + suffix,
				RequestSchema: withoutProvider(apicontract.Schema[EmbeddingRequest]()),
				Summary:       "Embed texts with an embedding alias",
				Description: "The OpenAI embeddings shape. model is an alias; input a string or at most 1000 strings. " +
					"The alias's fixed dimensions and input_type win, and a different value from the caller is a 400. " +
					"encoding_format is float only. The data policy is the alias's; a caller's provider object is a 400. " +
					"model in the answer is the upstream's model id. " + order + noRedirect + onBehalf + over,
				ResponseSchema: apicontract.Schema[EmbeddingResponse](),
			},
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/rerank", ID: "rerank" + suffix,
				RequestSchema: withoutProvider(apicontract.Schema[RerankRequest]()),
				Summary:       "Score documents against a query with a rerank alias",
				Description: "The Cohere and Jina rerank shape: model (an alias), query, documents (at most 1000), top_n. " +
					"results are index and relevance_score, best first. " + order + noRedirect + onBehalf + over,
				ResponseSchema: apicontract.Schema[RerankResponse](),
			},
			apicontract.Operation{
				Path: prefix + "/models", ID: "listModels" + suffix,
				Summary:     "List the aliases the caller may call",
				Description: "Each entry's id is the alias; model is the upstream's model id and dimensions its fixed size. limit is accepted and ignored: the whole list is answered (Claude Code's model discovery sends limit=1000). " + over,
				Parameters: []apicontract.Parameter{
					{Name: "limit", In: "query", Description: "Accepted for clients that page; the whole list is answered.", Schema: map[string]any{"type": "integer", "minimum": 1}},
				},
				ResponseSchema: apicontract.Schema[ModelList](),
			},
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/chat/completions", ID: "createChatCompletion" + suffix,
				RequestSchema: upstreamBody("The OpenAI chat completions request: model (an alias), messages, and the upstream's other fields."),
				Summary:       "Complete a chat with a chat alias",
				Description: "The OpenAI chat completions shape, streamed (stream: true, server-sent events) or whole. model is an alias; the body goes to the upstream with model set to the alias's model, the alias's data policy as provider, and stream_options.include_usage on a stream. A caller's provider object is a 400, and so are models and route when the alias or its fallback is on an upstream that sends the data policy. A body that names its model more than once (model twice, or a key such as Model) is a 400. " +
					"An upstream answer other than 200 reaches the caller as it came, except a 401 or 403 about the gateway's key and a redirect, which are a 502. On a 429, a 5xx, a timeout or an unreachable upstream the alias's fallback is tried once, before anything is sent. " +
					"A spent budget is a 429 budget_exceeded with Retry-After and X-Should-Retry: false. " + order +
					"A 200 answer the gateway priced (the alias's prices, or the upstream's own usage.cost) carries the call's cost in its usage object as cost_micros, an integer of millionths of a US dollar, the number its usage record gets: in the body, or in the stream's chunk that carries the usage. An unpriced call gets no cost_micros; the upstream's usage.cost stays as it came. " +
					"Bodies are at most 32 MiB; a streamed line is at most 8 MiB, and a longer one ends the stream. A caller that leaves a stream after its last content is charged the upstream's own usage, read for at most 60 s more; one that leaves earlier is charged an estimate, and the upstream request is canceled. " + onBehalf + over,
				ResponseSchema: apicontract.Schema[map[string]any](),
			},
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/messages", ID: "createMessage" + suffix,
				RequestSchema: upstreamBody("The Anthropic Messages request: model (an alias), max_tokens, messages, and the upstream's other fields."),
				Summary:       "Send an Anthropic Messages request with a messages alias",
				Description: "The Anthropic Messages API, passed through: the body unchanged but for model, set to the alias's model when it differs; anthropic-version and anthropic-beta forwarded as they are; a stream relayed event by event, pings included. " +
					"The gateway's own Anthropic key goes upstream; the caller's credential (Authorization or x-api-key: a platform token or a gateway key) never does. x-claude-code-session-id and x-claude-code-agent-id go into the usage record. " +
					"Errors the gateway makes are in Anthropic's shape (too_many_in_flight is a rate_limit_error); an upstream error reaches the caller as it came, with retry-after, x-should-retry and anthropic-ratelimit-* headers, except a 401 or 403 about the gateway's key and a redirect, which are a 502. A body that names its model more than once is a 400. Fallback, budget, calls in flight, the body's deadline and streams as for chat completions. " +
					"The usage record carries the thinking tokens (usage.output_tokens_details.thinking_tokens, part of the output). A 200 answer the alias prices carries the call's cost as usage.cost_micros (millionths of a US dollar, the number its usage record gets): in the body, or in the usage of a stream's message_delta event; no other event changes, and an unpriced call gets none. The alias's prices price web searches (usage.server_tool_use.web_search_requests) at prices.web_search each, and a request with inference_geo \"us\" at prices.us_factor times its token rates. " +
					"On a bedrock or vertex alias the body goes to the cloud's Anthropic endpoint less model, with the cloud's anthropic_version: the anthropic-beta values, split at commas, go into the body's anthropic_beta after its own (one that is not an array of strings is a 400), and to vertex also as its anthropic-beta header, the one request header a cloud is sent; a top-level cache_control is moved onto the last content block of the last message. A Bedrock stream arrives as Anthropic server-sent events and a cloud's error in Anthropic's shape. " + onBehalf + over,
				Parameters: []apicontract.Parameter{
					{Name: "beta", In: "query", Description: "Sent by Claude Code; passed on when true.", Schema: map[string]any{"type": "string"}},
				},
				ResponseSchema: apicontract.Schema[map[string]any](),
			},
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/messages/count_tokens", ID: "countMessageTokens" + suffix,
				RequestSchema: upstreamBody("The Anthropic count_tokens request: model (an alias), messages, and the upstream's other fields."),
				Summary:       "Count the tokens of an Anthropic Messages request",
				Description:   "Passed through like messages. It costs nothing, leaves no usage record and is not held to a budget, but counts among the caller's calls in flight. A body that names its model more than once is a 400. A bedrock or vertex alias answers 400: count_tokens is not offered by this upstream. " + onBehalf + over,
				Parameters: []apicontract.Parameter{
					{Name: "beta", In: "query", Description: "Passed on when true.", Schema: map[string]any{"type": "string"}},
				},
				ResponseSchema: apicontract.Schema[map[string]any](),
			},
		)
	}
	adminOnly := "Administrators of the gateway's account only. "
	ops = append(ops,
		apicontract.Operation{
			Path: adminBase + "/upstreams", ID: "listGatewayUpstreams",
			Summary:        "List the upstreams and their state",
			Description:    adminOnly + "Whether a key is present and the kind of the last failure; never the key. unpriced_aliases are the upstream's aliases that set no price while the upstream reports no cost: their calls count nothing against a budget. A balance estimate is monthly_limit_usd less the upstream's spend counter for the UTC month.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]UpstreamStatus](),
		},
		apicontract.Operation{
			Path: adminBase + "/aliases", ID: "listGatewayAliases",
			Summary:        "List the aliases",
			Description:    adminOnly + "Each alias's upstream, model, fixed parameters, data policy, prices and fallback. unpriced is true when the alias sets no price and its upstream reports no cost; fallback_policy is account when the alias accepts a fallback with a looser data policy.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]AliasInfo](),
		},
		apicontract.Operation{
			Path: adminBase + "/grants", ID: "listGatewayGrants",
			Summary:        "List the grants",
			Description:    adminOnly + "Stored grants and the host's static grants (static: true, read-only), by identity. A static grant carries the budget the host gave it, if any.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]GrantInfo](),
		},
		apicontract.Operation{
			Method: http.MethodPut, Path: adminBase + "/grants/{identity}", ID: "putGatewayGrant",
			RequestSchema:  apicontract.Schema[GrantInput](),
			Summary:        "Set the aliases an identity may call",
			Description:    adminOnly + "Body {aliases: [...]}; \"*\" allows every alias. The identity is a user's store id ({accountID}:{email}) or the public key of an agent or a service. Records who changed it and when. A static grant answers 409.",
			ResponseSchema: apicontract.Schema[GrantInfo](),
		},
		apicontract.Operation{
			Method: http.MethodDelete, Path: adminBase + "/grants/{identity}", ID: "deleteGatewayGrant",
			Summary:        "Remove an identity's stored grant",
			Description:    adminOnly + "A static grant answers 409.",
			ResponseSchema: apicontract.Schema[GrantDeleted](),
		},
	)
	ops = append(ops, managedOperations()...)
	ops = append(ops, keyOperations()...)
	ops = append(ops, budgetOperations()...)
	ops = append(ops, overrideOperations()...)
	ops = append(ops, catalogOperations()...)
	for i := range ops {
		ops[i].Tags = []string{Tag}
	}
	return apicontract.New("Model gateway", "", ops...)
}

// Tag is the OpenAPI tag of every gateway operation.
const Tag = "Gateway"

// OpenAPI is the gateway's OpenAPI document, as it serves it at
// /api/v1/openapi.json: every route, with no server.
func OpenAPI() []byte { return newContract().Document() }

// withoutProvider drops provider from a request schema: the field exists
// to be refused (the data policy is the alias's).
func withoutProvider(schema map[string]any) map[string]any {
	delete(schema["properties"].(map[string]any), "provider")
	return schema
}

// upstreamBody is a request body passed to the upstream: an object
// described, not a copy of a vendor's schema.
func upstreamBody(description string) map[string]any {
	return map[string]any{"type": "object", "description": description + " Passed to the upstream as it is but for model.", "additionalProperties": true}
}
