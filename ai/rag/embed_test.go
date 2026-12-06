package rag

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
)

// embedRequest is what the fake servers record.
type embedRequest struct {
	Path   string
	Auth   string
	Body   map[string]any
	Inputs []string
}

// fakeEmbeddings serves the OpenAI dialect (or Ollama's /api/embed when
// ollama is set). Each text's vector has native dimensions; component i is
// len(text)+i, so order and truncation can be checked. honour makes the
// server shorten to a requested "dimensions" itself. reverse answers the
// data items in reverse order, with their indexes.
type fakeEmbeddings struct {
	*httptest.Server
	native  int
	honour  bool
	reverse bool
	ollama  bool

	mu   sync.Mutex
	reqs []embedRequest
}

func newFakeEmbeddings(t *testing.T, native int, configure func(*fakeEmbeddings)) *fakeEmbeddings {
	t.Helper()
	f := &fakeEmbeddings{native: native}
	if configure != nil {
		configure(f)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeEmbeddings) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	var inputs []string
	if list, ok := body["input"].([]any); ok {
		for _, x := range list {
			inputs = append(inputs, x.(string))
		}
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, embedRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: body, Inputs: inputs})
	f.mu.Unlock()
	dims := f.native
	if d, ok := body["dimensions"].(float64); ok && f.honour {
		dims = int(d)
	}
	vecs := make([][]float32, len(inputs))
	for i, in := range inputs {
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(len(in) + j)
		}
		vecs[i] = v
	}
	if f.ollama {
		json.NewEncoder(w).Encode(map[string]any{"model": body["model"], "embeddings": vecs})
		return
	}
	type item struct {
		Object    string    `json:"object"`
		Embedding []float32 `json:"embedding"`
		Index     int       `json:"index"`
	}
	data := make([]item, len(vecs))
	for i, v := range vecs {
		data[i] = item{"embedding", v, i}
	}
	if f.reverse {
		for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
			data[i], data[j] = data[j], data[i]
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": body["model"], "data": data})
}

func (f *fakeEmbeddings) requests() []embedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]embedRequest(nil), f.reqs...)
}

func compatCred(endpoint string) ai.Credential {
	return ai.Credential{Name: "embed", ResourceType: ai.ResourceTypeEmbedding, Provider: ai.ProviderOpenAICompat,
		Endpoint: endpoint, Model: "embed", Bearer: "sk-embed-key-456"}
}

func assertUnit(t *testing.T, v []float32) {
	t.Helper()
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if math.Abs(math.Sqrt(s)-1) > 1e-5 {
		t.Errorf("vector length %v, want 1", math.Sqrt(s))
	}
}

// expected is the fake's vector for text, cut to dims and normalized.
func expected(text string, dims int) []float32 {
	v := make([]float32, dims)
	for j := range v {
		v[j] = float32(len(text) + j)
	}
	normalize(v)
	return v
}

func close32(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(float64(a[i]-b[i])) > 1e-6 {
			return false
		}
	}
	return true
}

func TestEmbeddingClientBatchesInOrder(t *testing.T) {
	f := newFakeEmbeddings(t, 8, func(f *fakeEmbeddings) { f.reverse = true })
	c, err := NewEmbeddingClient(compatCred(f.URL+"/v1"), EmbeddingOptions{BatchSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{"a", "bb", "ccc", "dddd", "eeeee"}
	vs, err := c.Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != len(texts) {
		t.Fatalf("%d vectors for %d texts", len(vs), len(texts))
	}
	for i, text := range texts {
		if !close32(vs[i], expected(text, 8)) {
			t.Errorf("vector %d is not %q's", i, text)
		}
		assertUnit(t, vs[i])
	}
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	for i, want := range [][]string{{"a", "bb"}, {"ccc", "dddd"}, {"eeeee"}} {
		r := reqs[i]
		if strings.Join(r.Inputs, ",") != strings.Join(want, ",") {
			t.Errorf("batch %d: %v", i, r.Inputs)
		}
		if r.Path != "/v1/embeddings" || r.Auth != "Bearer sk-embed-key-456" || r.Body["model"] != "embed" {
			t.Errorf("batch %d: %s %q %v", i, r.Path, r.Auth, r.Body["model"])
		}
		if _, ok := r.Body["dimensions"]; ok {
			t.Errorf("batch %d: dimensions sent without being asked", i)
		}
	}
	if c.Model() != "embed" || c.Dimensions() != 8 {
		t.Errorf("model %q dimensions %d", c.Model(), c.Dimensions())
	}
}

func TestEmbeddingClientServerHonoursDimensions(t *testing.T) {
	f := newFakeEmbeddings(t, 16, func(f *fakeEmbeddings) { f.honour = true })
	c, err := NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	if c.Dimensions() != 4 {
		t.Errorf("dimensions before a call %d, want 4", c.Dimensions())
	}
	vs, err := c.Embed(context.Background(), []string{"xy"})
	if err != nil {
		t.Fatal(err)
	}
	if !close32(vs[0], expected("xy", 4)) {
		t.Errorf("got %v", vs[0])
	}
	if d := f.requests()[0].Body["dimensions"]; d != float64(4) {
		t.Errorf("dimensions sent %v", d)
	}
}

func TestEmbeddingClientTruncatesWhenIgnored(t *testing.T) {
	// The server ignores dimensions (as llama.cpp does): the client keeps
	// the first four components and scales back to unit length.
	f := newFakeEmbeddings(t, 16, nil)
	c, err := NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	vs, err := c.Embed(context.Background(), []string{"xy", "abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"xy", "abcdef"} {
		if !close32(vs[i], expected(text, 4)) {
			t.Errorf("%q: got %v", text, vs[i])
		}
		assertUnit(t, vs[i])
		if cap(vs[i]) != 4 {
			t.Errorf("%q: the shortened vector keeps capacity %d", text, cap(vs[i]))
		}
	}
	if c.Dimensions() != 4 {
		t.Errorf("dimensions %d", c.Dimensions())
	}
}

func TestEmbeddingClientDimensionModes(t *testing.T) {
	f := newFakeEmbeddings(t, 16, nil)
	c, err := NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{Dimensions: 4, DimensionMode: DimensionsTruncate})
	if err != nil {
		t.Fatal(err)
	}
	vs, err := c.Embed(context.Background(), []string{"xy"})
	if err != nil || len(vs[0]) != 4 {
		t.Fatalf("truncate: %v %v", vs, err)
	}
	if _, ok := f.requests()[0].Body["dimensions"]; ok {
		t.Error("truncate mode sent dimensions")
	}

	c, err = NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{Dimensions: 4, DimensionMode: DimensionsExact})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"xy"}); !errors.Is(err, ErrMalformedEmbedding) {
		t.Errorf("exact mode with a server that ignores dimensions: %v", err)
	}

	// A model shorter than asked cannot be lengthened.
	c, err = NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{Dimensions: 32})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"xy"}); !errors.Is(err, ErrMalformedEmbedding) {
		t.Errorf("asking for more than the model has: %v", err)
	}
}

func TestEmbeddingClientVoyageAsksOutputDimension(t *testing.T) {
	f := newFakeEmbeddings(t, 8, nil)
	cred := ai.Credential{Provider: ai.ProviderVoyage, Endpoint: f.URL + "/v1", Bearer: "vk"}
	c, err := NewEmbeddingClient(cred, EmbeddingOptions{Dimensions: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	r := f.requests()[0]
	if r.Body["output_dimension"] != float64(4) || r.Body["dimensions"] != nil || r.Body["model"] != VoyageDefaultModel {
		t.Errorf("voyage request %v", r.Body)
	}
}

func TestEmbeddingClientOllama(t *testing.T) {
	f := newFakeEmbeddings(t, 6, func(f *fakeEmbeddings) { f.ollama = true; f.honour = true })
	cred := ai.Credential{Provider: ai.ProviderOllama, Endpoint: f.URL + "/v1"}
	c, err := NewEmbeddingClient(cred, EmbeddingOptions{Dimensions: 3})
	if err != nil {
		t.Fatal(err)
	}
	vs, err := c.Embed(context.Background(), []string{"a", "bcd"})
	if err != nil {
		t.Fatal(err)
	}
	if !close32(vs[0], expected("a", 3)) || !close32(vs[1], expected("bcd", 3)) {
		t.Errorf("got %v", vs)
	}
	r := f.requests()[0]
	if r.Path != "/api/embed" || r.Auth != "" || r.Body["model"] != OllamaDefaultModel || r.Body["dimensions"] != float64(3) {
		t.Errorf("ollama request %s %q %v", r.Path, r.Auth, r.Body)
	}
}

func TestEmbedderUsesTheClient(t *testing.T) {
	f := newFakeEmbeddings(t, 8, nil)
	embed, err := Embedder(compatCred(f.URL))
	if err != nil {
		t.Fatal(err)
	}
	v, err := embed(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if !close32(v, expected("hello", 8)) {
		t.Errorf("got %v", v)
	}
	r := f.requests()[0]
	if len(r.Inputs) != 1 || r.Body["dimensions"] != nil {
		t.Errorf("request %v", r.Body)
	}
}

const secretText = "the private text of chunk one"

func TestEmbeddingClientMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"not json":        `<html>` + secretText + `</html>`,
		"no data":         `{"embeddings":[[1,2]]}`,
		"too few":         `{"data":[{"embedding":[1,2],"index":0}]}`,
		"empty vector":    `{"data":[{"embedding":[],"index":0},{"embedding":[1,2],"index":1}]}`,
		"mixed lengths":   `{"data":[{"embedding":[1,2,3],"index":0},{"embedding":[1,2],"index":1}]}`,
		"zero vector":     `{"data":[{"embedding":[0,0],"index":0},{"embedding":[1,2],"index":1}]}`,
		"data not a list": `{"data":{"embedding":[1]}}`,
	}
	for name, body := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		c, err := NewEmbeddingClient(compatCred(srv.URL), EmbeddingOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Embed(context.Background(), []string{secretText, "two"})
		srv.Close()
		if !errors.Is(err, ErrMalformedEmbedding) {
			t.Errorf("%s: got %v", name, err)
			continue
		}
		assertNoLeak(t, name, err)
	}
}

func TestEmbeddingClientIndexFallback(t *testing.T) {
	// Indexes missing or repeated: the answer order is used.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":[{"embedding":[1,0]},{"embedding":[0,1]}]}`)
	}))
	defer srv.Close()
	c, _ := NewEmbeddingClient(compatCred(srv.URL), EmbeddingOptions{})
	vs, err := c.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if vs[0][0] != 1 || vs[1][1] != 1 {
		t.Errorf("got %v", vs)
	}
}

func TestEmbeddingClientStatusAndTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":"bad key sk-embed-key-456 for `+secretText+`"}`)
	}))
	defer srv.Close()
	c, _ := NewEmbeddingClient(compatCred(srv.URL), EmbeddingOptions{})
	_, err := c.Embed(context.Background(), []string{secretText})
	var se *EmbeddingStatusError
	if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("got %v", err)
	}
	assertNoLeak(t, "status", err)

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	c, _ = NewEmbeddingClient(compatCred(slow.URL), EmbeddingOptions{Timeout: 50 * time.Millisecond})
	_, err = c.Embed(context.Background(), []string{secretText})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline", err)
	}
	assertNoLeak(t, "timeout", err)
	if strings.Contains(err.Error(), slow.URL) {
		t.Errorf("the error names the URL: %v", err)
	}
}

func assertNoLeak(t *testing.T, name string, err error) {
	t.Helper()
	for _, leak := range []string{secretText, "sk-embed-key-456"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("%s: error carries %q: %v", name, leak, err)
		}
	}
}

func TestNewEmbeddingClientOptions(t *testing.T) {
	cred := compatCred("http://embed.example/v1")
	if _, err := NewEmbeddingClient(cred, EmbeddingOptions{Dimensions: -1}); err == nil {
		t.Error("negative dimensions accepted")
	}
	if _, err := NewEmbeddingClient(cred, EmbeddingOptions{DimensionMode: 9}); err == nil {
		t.Error("unknown mode accepted")
	}
	bad := cred
	bad.Endpoint = "embed.example"
	if _, err := NewEmbeddingClient(bad, EmbeddingOptions{}); err == nil {
		t.Error("an endpoint without a scheme accepted")
	}
	if c, err := NewEmbeddingClient(cred, EmbeddingOptions{}); err != nil || c.Dimensions() != 0 {
		t.Errorf("zero options: %v %v", c, err)
	}
	if vs, err := (&EmbeddingClient{}).Embed(context.Background(), nil); vs != nil || err != nil {
		t.Errorf("no texts: %v %v", vs, err)
	}
}

func TestEmbeddingClientSendsInputType(t *testing.T) {
	f := newFakeEmbeddings(t, 4, nil)
	c, err := NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{InputType: "query"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"xy"}); err != nil {
		t.Fatal(err)
	}
	plain, err := NewEmbeddingClient(compatCred(f.URL), EmbeddingOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Embed(context.Background(), []string{"xy"}); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if got := reqs[0].Body["input_type"]; got != "query" {
		t.Errorf("input_type sent %v, want query", got)
	}
	if _, ok := reqs[1].Body["input_type"]; ok {
		t.Error("input_type sent without being set")
	}
}

func TestShorten(t *testing.T) {
	v, err := Shorten([]float32{3, 4, 12, 5}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 2 || math.Abs(float64(v[0])-0.6) > 1e-6 || math.Abs(float64(v[1])-0.8) > 1e-6 {
		t.Fatalf("got %v, want [0.6 0.8]", v)
	}
	if _, err := Shorten([]float32{1, 2}, 3); err == nil {
		t.Fatal("a shorter vector must be an error")
	}
	if _, err := Shorten([]float32{0, 0, 1}, 2); err == nil {
		t.Fatal("a zero vector must be an error")
	}
}
