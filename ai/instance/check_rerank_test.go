package instance

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeReranker answers /v1/rerank for the key good-rerank-key and 401
// otherwise, and records the documents it was sent.
func fakeReranker(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good-rerank-key" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":"bad key"}`)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCredentialTestRouteRerank(t *testing.T) {
	good := fakeReranker(t, `{"results":[{"index":0,"relevance_score":0.9},{"index":1,"relevance_score":0.1}]}`)
	broken := fakeReranker(t, `{"results":[{"index":7,"relevance_score":0.9}]}`)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	creds := map[string]ai.Credential{
		"good":    {Name: "good", Endpoint: good.URL + "/v1", Model: "rerank", Bearer: "good-rerank-key"},
		"badkey":  {Name: "badkey", Endpoint: good.URL + "/v1", Model: "rerank", Bearer: "wrong-rerank-key"},
		"noroute": {Name: "noroute", Endpoint: good.URL + "/v2", Model: "rerank", Bearer: "good-rerank-key"},
		"broken":  {Name: "broken", Endpoint: broken.URL + "/v1", Model: "rerank", Bearer: "good-rerank-key"},
		"dead":    {Name: "dead", Endpoint: dead.URL, Model: "rerank"},
		"nomodel": {Name: "nomodel", Endpoint: good.URL + "/v1"},
	}
	test := func(name string) CheckResult {
		t.Helper()
		cred := creds[name]
		h := newHarness(t, func(o *Options) { o.Credentials = ai.StaticCredentials{RerankCredential: &cred} })
		rr := h.do("alice", http.MethodPost, "/api/v1/ai/credentials/test", fmt.Sprintf(`{"name":%q,"kind":"ai_rerank"}`, name))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.NotContains(t, rr.Body.String(), "-rerank-key", "the key never reaches the answer")
		var out CheckResult
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &out))
		assert.Equal(t, "ai_rerank", out.Kind)
		return out
	}

	out := test("good")
	assert.True(t, out.OK, out.Message)
	assert.Contains(t, out.Message, "2 documents scored")

	for name, kind := range map[string]string{
		"badkey":  "auth",
		"noroute": "not_found",
		"broken":  "rejected",
		"dead":    "unreachable",
		"nomodel": "unsupported",
	} {
		out := test(name)
		assert.False(t, out.OK, name)
		assert.Equal(t, kind, out.ErrorKind, "%s: %s", name, out.Message)
	}
}

func TestCredentialTestRouteRerankWithoutResolver(t *testing.T) {
	// mapCreds predates rerank credentials: none can be named.
	h := newHarness(t, nil)
	rr := h.do("alice", http.MethodPost, "/api/v1/ai/credentials/test", `{"name":"any","kind":"ai_rerank"}`)
	assert.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
}
