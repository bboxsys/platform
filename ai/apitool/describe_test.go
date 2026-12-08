package apitool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/bboxsys/platform/ai"
)

// sent is what a handler received.
type sent struct {
	method, path string
	query        url.Values
	body         string
}

// recordingHandler records every request it serves and answers 204.
type recordingHandler struct{ got []sent }

func (h *recordingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	h.got = append(h.got, sent{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.Query(), body: string(body)})
	w.WriteHeader(http.StatusNoContent)
}

// wrapped is a host's wrapper that runs the tool it wraps unchanged.
type wrapped struct{ ai.Tool }

func (w wrapped) Unwrap() ai.Tool { return w.Tool }

// opaque wraps a tool without saying so.
type opaque struct{ ai.Tool }

// TestDescribe checks that Describe reports exactly what the tool then
// sends through its handler, for generated operations and the generic
// request tool, and refuses what the tool would refuse.
func TestDescribe(t *testing.T) {
	h := &recordingHandler{}
	o := Options{Prefix: "t_", Include: func(method, path string) bool { return path != "/api/v1/secret" }}
	tools, err := FromOpenAPI([]byte(testSpec), h, o)
	if err != nil {
		t.Fatal(err)
	}
	tools = append(tools, NewRequestTool(h, o))

	cases := []struct {
		name  string
		tool  string
		input string
		want  *Request // nil: refused
	}{
		{"list with query", "t_list_things", `{"limit":5,"tag":["a","b c"]}`,
			&Request{Method: "GET", Path: "/api/v1/things", Query: url.Values{"limit": {"5"}, "tag": {"a", "b c"}}}},
		{"list without input", "t_list_things", ``, &Request{Method: "GET", Path: "/api/v1/things"}},
		{"path escaped", "t_get_api_thing", `{"id":"a b c?"}`, &Request{Method: "GET", Path: "/api/v1/things/a%20b%20c%3F"}},
		{"path parameter with a slash", "t_get_api_thing", `{"id":"a/b"}`, nil},
		{"path parameter a dot segment", "t_get_api_thing", `{"id":".."}`, nil},
		{"body compacted", "t_create_thing", `{"body": {"name": "n",  "owner": {"email": "x@example.com"}}}`,
			&Request{Method: "POST", Path: "/api/v1/things", Body: json.RawMessage(`{"name":"n","owner":{"email":"x@example.com"}}`)}},
		{"delete", "t_delete_api_v1_things_id", `{"id":"one"}`, &Request{Method: "DELETE", Path: "/api/v1/things/one"}},
		{"missing path parameter", "t_get_api_thing", `{}`, nil},
		{"invalid input", "t_get_api_thing", `[1]`, nil},
		{"request tool", "t_api_request", `{"method":"patch","path":"/api/v1/things/a%20b?x=1","query":{"y":[2,3]},"body":{"a": 1}}`,
			&Request{Method: "PATCH", Path: "/api/v1/things/a%20b", Query: url.Values{"x": {"1"}, "y": {"2", "3"}}, Body: json.RawMessage(`{"a":1}`)}},
		{"request tool excluded", "t_api_request", `{"method":"GET","path":"/api/v1/secret"}`, nil},
		{"request tool outside api", "t_api_request", `{"method":"GET","path":"/jwt"}`, nil},
		{"request tool dot segment", "t_api_request", `{"method":"GET","path":"/api/v1/../jwt"}`, nil},
		{"request tool no method", "t_api_request", `{"path":"/api/v1/things"}`, nil},
	}
	ctx := ai.WithCaller(context.Background(), ai.Caller{AccountID: "acct", UserID: "user", Bearer: "tok"})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := byName(t, tools, tc.tool)
			for _, form := range []ai.Tool{tool, wrapped{tool}, wrapped{wrapped{tool}}} {
				got, ok := Describe(form, json.RawMessage(tc.input))
				if tc.want == nil {
					if ok {
						t.Errorf("Describe = %+v, want refused", got)
					}
					continue
				}
				if !ok || !reflect.DeepEqual(got, *tc.want) {
					t.Errorf("Describe = %+v %v, want %+v", got, ok, *tc.want)
				}
			}

			// What the tool then sends is what Describe said.
			h.got = nil
			if _, err := tool.Execute(ctx, json.RawMessage(tc.input)); err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if len(h.got) != 0 {
					t.Errorf("a refused input reached the handler: %+v", h.got)
				}
				return
			}
			if len(h.got) != 1 {
				t.Fatalf("handler saw %d requests", len(h.got))
			}
			r := h.got[0]
			wantQuery := tc.want.Query
			if wantQuery == nil {
				wantQuery = url.Values{}
			}
			if r.method != tc.want.Method || r.path != tc.want.Path || !reflect.DeepEqual(r.query, wantQuery) || r.body != string(tc.want.Body) {
				t.Errorf("sent %+v, described %+v", r, *tc.want)
			}
		})
	}

	// Other tools, and API tools behind a wrapper that does not unwrap.
	other := ai.NewTool("other", "", nil, false, nil)
	for _, tool := range []ai.Tool{other, wrapped{other}, opaque{byName(t, tools, "t_list_things")}, nil} {
		if got, ok := Describe(tool, json.RawMessage(`{}`)); ok {
			t.Errorf("Describe(%T) = %+v, want false", tool, got)
		}
	}
}
