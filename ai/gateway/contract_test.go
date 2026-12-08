package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenAPIMatchesRoutes: the router and the document name the same
// routes; every operation is tagged, every POST and PUT has a request
// body, and every {name} of a path is a declared path parameter.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	f := newFixture(t)
	var doc struct {
		Paths map[string]map[string]struct {
			Tags        []string        `json:"tags"`
			RequestBody json.RawMessage `json:"requestBody"`
			Parameters  []struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(OpenAPI(), &doc))
	documented := map[string]bool{}
	for path, item := range doc.Paths {
		for method, op := range item {
			key := strings.ToUpper(method) + " " + path
			documented[key] = true
			assert.Equal(t, []string{Tag}, op.Tags, key)
			if method == "post" || method == "put" {
				assert.NotEmpty(t, op.RequestBody, "%s has no request body", key)
			}
			declared := map[string]bool{}
			for _, p := range op.Parameters {
				if p.In == "path" {
					declared[p.Name] = true
				}
			}
			for _, segment := range strings.Split(path, "/") {
				if strings.HasPrefix(segment, "{") {
					assert.True(t, declared[strings.Trim(segment, "{}")], "%s does not declare %s", key, segment)
				}
			}
		}
	}
	routed := map[string]bool{}
	require.NoError(t, f.gw.Router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || tpl == "/api/v1/openapi.json" {
			return nil
		}
		methods, err := route.GetMethods()
		if err != nil {
			return nil
		}
		for _, m := range methods {
			routed[m+" "+tpl] = true
		}
		return nil
	}))
	for r := range routed {
		assert.True(t, documented[r], "%s is routed but not documented", r)
	}
	for d := range documented {
		assert.True(t, routed[d], "%s is documented but not routed", d)
	}
	assert.Len(t, documented, 21)
}
