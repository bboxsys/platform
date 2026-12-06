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
				Summary: "Embed texts with an embedding alias",
				Description: "The OpenAI embeddings shape. model is an alias; input a string or at most 1000 strings. " +
					"The alias's fixed dimensions and input_type win, and a different value from the caller is a 400. " +
					"encoding_format is float only. The data policy is the alias's; a caller's provider object is a 400. " +
					"model in the answer is the upstream's model id. " + over,
				ResponseSchema: apicontract.Schema[EmbeddingResponse](),
			},
			apicontract.Operation{
				Method: http.MethodPost, Path: prefix + "/rerank", ID: "rerank" + suffix,
				Summary: "Score documents against a query with a rerank alias",
				Description: "The Cohere and Jina rerank shape: model (an alias), query, documents (at most 1000), top_n. " +
					"results are index and relevance_score, best first. " + over,
				ResponseSchema: apicontract.Schema[RerankResponse](),
			},
			apicontract.Operation{
				Path: prefix + "/models", ID: "listModels" + suffix,
				Summary:        "List the aliases the caller may call",
				Description:    "Each entry's id is the alias; model is the upstream's model id and dimensions its fixed size. " + over,
				ResponseSchema: apicontract.Schema[ModelList](),
			},
		)
	}
	adminOnly := "Administrators of the gateway's account only. "
	ops = append(ops,
		apicontract.Operation{
			Path: adminBase + "/upstreams", ID: "listGatewayUpstreams",
			Summary:        "List the upstreams and their state",
			Description:    adminOnly + "Whether a key is present and the kind of the last failure; never the key.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]UpstreamStatus](),
		},
		apicontract.Operation{
			Path: adminBase + "/aliases", ID: "listGatewayAliases",
			Summary:        "List the aliases",
			Description:    adminOnly + "Each alias's upstream, model, fixed parameters and data policy.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]AliasInfo](),
		},
		apicontract.Operation{
			Path: adminBase + "/grants", ID: "listGatewayGrants",
			Summary:        "List the grants",
			Description:    adminOnly + "Stored grants and the host's static grants (static: true, read-only), by identity.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]GrantInfo](),
		},
		apicontract.Operation{
			Method: http.MethodPut, Path: adminBase + "/grants/{identity}", ID: "putGatewayGrant",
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
	ops = append(ops, keyOperations()...)
	ops = append(ops, budgetOperations()...)
	return apicontract.New("Model gateway", "", ops...)
}
