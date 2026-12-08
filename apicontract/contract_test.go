package apicontract

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestContractRejectsUnknownAndMissingInputsBeforeDispatch(t *testing.T) {
	c := New("test", "/api", Operation{Path: "/resources", ID: "list", Summary: "List", Parameters: append([]Parameter{Query("api_version", "Kubernetes API version", true), Boolean("cached", "Read saved objects")}, Paging()...)})
	calls := 0
	handler := c.Wrap("GET", "/resources", func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(204) })
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"?api_version=v1&cached=true&limit=2", 204},
		{"?resource=nodes", 400},
		{"?api_version=v1&cached=maybe", 400},
		{"?api_version=v1&limit=201", 400},
		{"?api_version=v1&offset=-1", 400},
		{"?api_version=v1&label_selector=x", 400},
	} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("GET", "/resources"+tc.query, nil))
		if w.Code != tc.want {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body.String())
		}
		if w.Code == 400 {
			if !json.Valid(w.Body.Bytes()) || w.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("invalid problem response: %s", w.Body.String())
			}
		}
	}
	if calls != 1 {
		t.Fatalf("invalid queries reached service: %d", calls)
	}
}
func TestPaginationEmptyAndPastEnd(t *testing.T) {
	for _, tc := range []struct {
		url               string
		total, start, end int
		more              bool
	}{
		{"/?limit=2&offset=1", 5, 1, 3, true},
		{"/?limit=2&offset=4", 5, 4, 5, false},
		{"/?limit=2&offset=100", 5, 5, 5, false},
		{"/", 0, 0, 0, false},
	} {
		p := Pagination(httptest.NewRequest("GET", tc.url, nil), tc.total)
		start, end := p.Bounds()
		if start != tc.start || end != tc.end || p.HasMore != tc.more {
			t.Fatalf("%s: %#v bounds %d %d", tc.url, p, start, end)
		}
		if p.HasMore && (p.NextOffset == nil || *p.NextOffset != end) {
			t.Fatalf("wrong next offset: %#v", p)
		}
	}
}

// TestDocumentCarriesTagsBodiesAndPathParameters: tags and a request
// schema reach the document, every undeclared {name} of a path becomes a
// required path parameter ahead of the declared ones, a declared one is
// not repeated, and NewWithInfo sets the description.
func TestDocumentCarriesTagsBodiesAndPathParameters(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	c := NewWithInfo(Info{Title: "T", Description: "D"}, "/api/{tenant}",
		Operation{Method: "PUT", Path: "/items/{id}", ID: "putItem", Summary: "Put", Tags: []string{"Items"},
			RequestSchema: Schema[input](), Parameters: []Parameter{Query("dry", "Dry run", false)}},
		Operation{Path: "/items/{id}", ID: "getItem", Summary: "Get",
			Parameters: []Parameter{{Name: "id", In: "path", Description: "Declared", Required: true, Schema: map[string]any{"type": "string"}}}},
	)
	var doc struct {
		Info  map[string]string `json:"info"`
		Paths map[string]map[string]struct {
			Tags        []string         `json:"tags"`
			Parameters  []Parameter      `json:"parameters"`
			RequestBody *json.RawMessage `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(c.Document(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info["title"] != "T" || doc.Info["description"] != "D" {
		t.Fatalf("info: %v", doc.Info)
	}
	put := doc.Paths["/api/{tenant}/items/{id}"]["put"]
	if len(put.Tags) != 1 || put.Tags[0] != "Items" || put.RequestBody == nil {
		t.Fatalf("put: %+v", put)
	}
	names := []string{}
	for _, p := range put.Parameters {
		names = append(names, p.In+":"+p.Name)
		if p.In == "path" && !p.Required {
			t.Fatalf("path parameter %s not required", p.Name)
		}
	}
	if got := fmt.Sprint(names); got != "[path:tenant path:id query:dry]" {
		t.Fatalf("put parameters: %s", got)
	}
	get := doc.Paths["/api/{tenant}/items/{id}"]["get"]
	if get.RequestBody != nil || len(get.Tags) != 0 {
		t.Fatalf("get: %+v", get)
	}
	names = names[:0]
	for _, p := range get.Parameters {
		names = append(names, p.In+":"+p.Name+":"+p.Description)
	}
	if got := fmt.Sprint(names); got != "[path:tenant:The tenant of the path. path:id:Declared]" {
		t.Fatalf("get parameters: %s", got)
	}
	if New("x", "").Document() == nil || !json.Valid(New("x", "", Operation{Path: "/a", ID: "a", Summary: "A"}).Document()) {
		t.Fatal("New")
	}
}
