package admin

import _ "embed"

//go:embed openapi.json
var openapiSpec []byte

// OpenAPI is the admin API's OpenAPI document, as the admin server serves
// it at /api/v1/openapi.json. Callers must not modify it.
func OpenAPI() []byte { return openapiSpec }
