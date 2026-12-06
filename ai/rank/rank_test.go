package rank

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
)

func ids(s []Scored) []string {
	out := make([]string, len(s))
	for i, x := range s {
		out[i] = x.ID
	}
	return out
}

func TestFuse(t *testing.T) {
	got := Fuse([][]string{{"a", "b", "c"}, {"c", "a", "d"}}, FuseOptions{})
	// a: 1/61 + 1/62, c: 1/63 + 1/61, b: 1/62, d: 1/63.
	if want := []string{"a", "c", "b", "d"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("order %v, want %v", ids(got), want)
	}
	if want := 1.0/61 + 1.0/62; !near(got[0].Score, want) {
		t.Errorf("score of a %v, want %v", got[0].Score, want)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestFuseTiesAreByID(t *testing.T) {
	got := Fuse([][]string{{"b", "a"}, {"a", "b"}}, FuseOptions{})
	if want := []string{"a", "b"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("order %v, want %v", ids(got), want)
	}
}

func TestFuseRepeatsAndEmptyIDs(t *testing.T) {
	// The repeated a and the empty id do not push c down to rank 3.
	got := Fuse([][]string{{"a", "", "a", "c"}}, FuseOptions{K: 1})
	if want := []Scored{{"a", 1.0 / 2}, {"c", 1.0 / 3}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFuseWeightsAndK(t *testing.T) {
	lists := [][]string{{"a", "b"}, {"b", "a"}}
	got := Fuse(lists, FuseOptions{Weights: []float64{1, 2}})
	if ids(got)[0] != "b" {
		t.Errorf("weighted second list should put b first: %v", got)
	}
	got = Fuse(lists, FuseOptions{Weights: []float64{0}})
	if ids(got)[0] != "b" || !near(got[0].Score, 1.0/61) {
		t.Errorf("a zero weight should mute the first list: %v", got)
	}
	got = Fuse(lists, FuseOptions{K: 10, Weights: []float64{3}})
	if want := 3.0/11 + 1.0/12; got[0].ID != "a" || !near(got[0].Score, want) {
		t.Errorf("K 10, weight 3: %v, want a %v", got, want)
	}
	if len(Fuse(nil, FuseOptions{})) != 0 {
		t.Error("no lists should fuse to nothing")
	}
}

func TestReorder(t *testing.T) {
	got := Reorder(5, []Relevance{{3, 0.9}, {9, 0.8}, {1, 0.5}, {3, 0.1}, {-1, 0}})
	if want := []int{3, 1, 0, 2, 4}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := Reorder(3, nil); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("no results: %v", got)
	}
}

// rerankServer answers with handle and records the last request.
type rerankServer struct {
	*httptest.Server
	mu   sync.Mutex
	path string
	auth string
	req  rerankRequest
}

func newRerankServer(t *testing.T, handle func(w http.ResponseWriter, req rerankRequest)) *rerankServer {
	t.Helper()
	s := &rerankServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rerankRequest
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.path, s.auth, s.req = r.URL.Path, r.Header.Get("Authorization"), req
		s.mu.Unlock()
		handle(w, req)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *rerankServer) last() (string, string, rerankRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path, s.auth, s.req
}

func cred(endpoint string) ai.Credential {
	return ai.Credential{Name: "rerank", ResourceType: ai.ResourceTypeRerank, Provider: ai.ProviderOpenAICompat,
		Endpoint: endpoint, Model: "bge-reranker", Bearer: "sk-secret-key-123"}
}

func newClient(t *testing.T, c ai.Credential, o ClientOptions) *Client {
	t.Helper()
	cl, err := NewClient(c, o)
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

// scoreByLength answers every document with a score of its length, in
// input order (unsorted, as some servers answer), cut to top_n.
func scoreByLength(w http.ResponseWriter, req rerankRequest) {
	type result struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	}
	var out []result
	for i, d := range req.Documents {
		out = append(out, result{i, float64(len(d))})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": out})
}

func TestRerankOrdersByScore(t *testing.T) {
	srv := newRerankServer(t, scoreByLength)
	c := newClient(t, cred(srv.URL+"/v1"), ClientOptions{})
	got, err := c.Rerank(context.Background(), "q", []string{"aa", "aaaa", "a", "aaa"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []Relevance{{1, 4}, {3, 3}, {0, 2}, {2, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	path, auth, req := srv.last()
	if path != "/v1/rerank" {
		t.Errorf("path %q", path)
	}
	if auth != "Bearer sk-secret-key-123" {
		t.Errorf("auth %q", auth)
	}
	if req.Model != "bge-reranker" || req.Query != "q" || req.TopN != 4 || len(req.Documents) != 4 {
		t.Errorf("request %+v", req)
	}
}

func TestRerankEndpointForms(t *testing.T) {
	srv := newRerankServer(t, scoreByLength)
	for endpoint, want := range map[string]string{
		srv.URL:                "/rerank",
		srv.URL + "/":          "/rerank",
		srv.URL + "/v1/":       "/v1/rerank",
		srv.URL + "/v1/rerank": "/v1/rerank",
	} {
		c := newClient(t, cred(endpoint), ClientOptions{})
		if _, err := c.Rerank(context.Background(), "q", []string{"a"}, 1); err != nil {
			t.Fatalf("%s: %v", endpoint, err)
		}
		if path, _, _ := srv.last(); path != want {
			t.Errorf("%s: path %q, want %q", endpoint, path, want)
		}
	}
}

func TestRerankWithoutKeySendsNoAuth(t *testing.T) {
	srv := newRerankServer(t, scoreByLength)
	cr := cred(srv.URL)
	cr.Bearer = ""
	if _, err := newClient(t, cr, ClientOptions{}).Rerank(context.Background(), "q", []string{"a"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, auth, _ := srv.last(); auth != "" {
		t.Errorf("auth %q, want none", auth)
	}
}

func TestRerankTopN(t *testing.T) {
	// The server ignores top_n; the client still cuts.
	srv := newRerankServer(t, scoreByLength)
	c := newClient(t, cred(srv.URL), ClientOptions{})
	got, err := c.Rerank(context.Background(), "q", []string{"aa", "aaaa", "a"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Relevance{{1, 4}, {0, 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, _, req := srv.last(); req.TopN != 2 {
		t.Errorf("top_n %d, want 2", req.TopN)
	}
	if _, err := c.Rerank(context.Background(), "q", []string{"a", "b"}, 10); err != nil {
		t.Fatal(err)
	}
	if _, _, req := srv.last(); req.TopN != 2 {
		t.Errorf("top_n over the document count should be the count: %d", req.TopN)
	}
}

func TestRerankPartialResults(t *testing.T) {
	srv := newRerankServer(t, func(w http.ResponseWriter, _ rerankRequest) {
		io.WriteString(w, `{"id":"x","results":[{"index":2,"relevance_score":0.7,"document":{"text":"c"}}],"meta":{}}`)
	})
	got, err := newClient(t, cred(srv.URL), ClientOptions{}).Rerank(context.Background(), "q", []string{"a", "b", "c"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Relevance{{2, 0.7}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if order := Reorder(3, got); !reflect.DeepEqual(order, []int{2, 0, 1}) {
		t.Errorf("reorder %v", order)
	}
}

func TestRerankNoDocumentsSendsNothing(t *testing.T) {
	called := false
	srv := newRerankServer(t, func(http.ResponseWriter, rerankRequest) { called = true })
	got, err := newClient(t, cred(srv.URL), ClientOptions{}).Rerank(context.Background(), "q", nil, 5)
	if err != nil || got != nil || called {
		t.Fatalf("got %v %v, called %v", got, err, called)
	}
}

const secretDoc = "the private text of document one"

func TestRerankMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"not json":           `<html>` + secretDoc + `</html>`,
		"no results":         `{"data":[{"index":0,"relevance_score":1}]}`,
		"results not a list": `{"results":{"index":0}}`,
		"index too large":    `{"results":[{"index":5,"relevance_score":1}]}`,
		"negative index":     `{"results":[{"index":-1,"relevance_score":1}]}`,
		"repeated index":     `{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":0.5}]}`,
		"no score":           `{"results":[{"index":0,"score":1}]}`,
		"no index":           `{"results":[{"relevance_score":1}]}`,
	}
	for name, body := range cases {
		srv := newRerankServer(t, func(w http.ResponseWriter, _ rerankRequest) { io.WriteString(w, body) })
		got, err := newClient(t, cred(srv.URL), ClientOptions{}).Rerank(context.Background(), "q", []string{secretDoc, "two"}, 0)
		if err == nil {
			t.Errorf("%s: expected an error, got %v", name, got)
			continue
		}
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: error %v is not ErrMalformed", name, err)
		}
		assertClean(t, name, err)
	}
}

func TestRerankStatusErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusBadRequest, http.StatusInternalServerError} {
		srv := newRerankServer(t, func(w http.ResponseWriter, req rerankRequest) {
			w.WriteHeader(code)
			io.WriteString(w, `{"error":"bad input: `+req.Documents[0]+` key sk-secret-key-123"}`)
		})
		_, err := newClient(t, cred(srv.URL), ClientOptions{}).Rerank(context.Background(), "q", []string{secretDoc}, 0)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != code {
			t.Errorf("%d: got %v", code, err)
			continue
		}
		assertClean(t, http.StatusText(code), err)
	}
}

func TestRerankTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := newRerankServer(t, func(w http.ResponseWriter, req rerankRequest) {
		<-release
		scoreByLength(w, req)
	})
	defer close(release)
	c := newClient(t, cred(srv.URL), ClientOptions{Timeout: 50 * time.Millisecond})
	start := time.Now()
	_, err := c.Rerank(context.Background(), "q", []string{secretDoc}, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	assertClean(t, "timeout", err)
	if strings.Contains(err.Error(), srv.URL) {
		t.Errorf("the error names the URL: %v", err)
	}
}

func TestRerankUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	_, err := newClient(t, cred(url), ClientOptions{}).Rerank(context.Background(), "q", []string{secretDoc}, 0)
	if err == nil {
		t.Fatal("expected an error")
	}
	assertClean(t, "unreachable", err)
}

func assertClean(t *testing.T, name string, err error) {
	t.Helper()
	for _, leak := range []string{secretDoc, "sk-secret-key-123"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("%s: error carries %q: %v", name, leak, err)
		}
	}
}

func TestNewClientChecksTheCredential(t *testing.T) {
	ok := cred("http://rerank.example/v1")
	cases := map[string]func(*ai.Credential){
		"wrong type":     func(c *ai.Credential) { c.ResourceType = ai.ResourceTypeEmbedding },
		"wrong provider": func(c *ai.Credential) { c.Provider = ai.ProviderVoyage },
		"no endpoint":    func(c *ai.Credential) { c.Endpoint = "" },
		"bad endpoint":   func(c *ai.Credential) { c.Endpoint = "rerank.example" },
		"no model":       func(c *ai.Credential) { c.Model = " " },
	}
	for name, mutate := range cases {
		c := ok
		mutate(&c)
		if _, err := NewClient(c, ClientOptions{}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	plain := ok
	plain.ResourceType, plain.Provider = "", ""
	if _, err := NewClient(plain, ClientOptions{}); err != nil {
		t.Errorf("type and provider may be empty: %v", err)
	}
	if c := newClient(t, ok, ClientOptions{}); c.Model() != "bge-reranker" {
		t.Errorf("model %q", c.Model())
	}
}
