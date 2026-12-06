package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/philippgille/chromem-go"
)

// Default endpoints and models for the embedding providers.
const (
	VoyageEndpoint     = "https://api.voyageai.com/v1"
	VoyageDefaultModel = "voyage-3"
	OllamaEndpoint     = ai.OllamaDefaultEndpoint + "/api"
	OllamaDefaultModel = "nomic-embed-text"
)

const (
	// DefaultEmbeddingBatch is how many texts one embedding request
	// carries unless EmbeddingOptions.BatchSize says otherwise.
	DefaultEmbeddingBatch = 64
	// DefaultEmbeddingTimeout bounds one embedding request.
	DefaultEmbeddingTimeout = 60 * time.Second
	// maxEmbeddingAnswer bounds an answer read from the server: 64 texts of
	// 4096 dimensions as JSON numbers is about 6 MB.
	maxEmbeddingAnswer = 64 << 20
)

// DimensionMode says how EmbeddingOptions.Dimensions is obtained.
type DimensionMode int

const (
	// DimensionsAsk sends the size to the server (dimensions for OpenAI
	// and Ollama, output_dimension for Voyage) and shortens on the client
	// a vector that comes back longer, because the server ignored it. The
	// default.
	DimensionsAsk DimensionMode = iota
	// DimensionsTruncate never sends the size, for a server that refuses
	// the parameter, and shortens every vector on the client.
	DimensionsTruncate
	// DimensionsExact sends the size and fails when a vector of another
	// length comes back.
	DimensionsExact
)

// EmbeddingOptions configure NewEmbeddingClient. The zero value is the
// behaviour of Embedder: the model's own size, batches of
// DefaultEmbeddingBatch, DefaultEmbeddingTimeout per request.
type EmbeddingOptions struct {
	// Dimensions is the vector length wanted; zero keeps the model's own.
	// Shortening keeps the first Dimensions components and scales the
	// vector back to unit length, which is how a Matryoshka model (Qwen3
	// Embedding, OpenAI text-embedding-3, nomic-embed-text v1.5, Voyage 3.5)
	// is meant to be shortened; for any other model it degrades the
	// vectors. A product that lets the credential decide passes
	// cred.IntTag(ai.TagDimensions, 0).
	Dimensions int
	// DimensionMode says how Dimensions is obtained; see DimensionMode.
	DimensionMode DimensionMode
	// BatchSize is the most texts one request carries; zero means
	// DefaultEmbeddingBatch. Gateways and servers cap it (Voyage at 1000,
	// llama.cpp by its batch size in tokens), so keep it modest.
	BatchSize int
	// Timeout bounds one request; zero means DefaultEmbeddingTimeout. The
	// context passed to Embed still applies.
	Timeout time.Duration
	// HTTPClient sends the requests; nil means a new client without a
	// timeout of its own (Timeout is applied through the context).
	HTTPClient *http.Client
	// InputType, when set, is sent as input_type to Voyage and
	// OpenAI-compatible endpoints: "query" for a search query, "document"
	// for a text to be found. Ollama has no such field and ignores it. A
	// product that embeds both makes one client for each.
	InputType string
}

// EmbeddingClient embeds texts with one embedding credential. Voyage and
// OpenAI-compatible endpoints get POST {endpoint}/embeddings with an
// array input; Ollama gets its native batch route, POST {root}/api/embed.
// Vectors come back as float32, unit length, in input order, all of one
// length within a call.
//
// Errors name the status, the kind of malformed answer, or the transport
// failure; they never carry the texts, the server's answer body, or the
// key.
type EmbeddingClient struct {
	name     string
	provider string
	url      string
	model    string
	bearer   string
	dimParam string // the request field that carries the size, "" for none
	opts     EmbeddingOptions
	http     *http.Client
	dims     atomic.Int64
}

// NewEmbeddingClient builds an embedding client for an embedding
// credential, chosen by cred.Provider:
//
//   - ai.ProviderVoyage: Voyage's OpenAI-compatible endpoint
//     (VoyageEndpoint unless cred.Endpoint is set), model VoyageDefaultModel
//     unless cred.Model is set; the bearer is the Voyage API key.
//   - ai.ProviderOpenAICompat: any OpenAI-compatible /embeddings endpoint,
//     a LiteLLM gateway included (cred.Endpoint is its /v1 base, cred.Model
//     the alias); endpoint and model are required, the bearer is optional
//     for local servers.
//   - ai.ProviderOllama: Ollama's native API under the server root
//     (ai.OllamaBaseURL: http://localhost:11434 unless cred.Endpoint is
//     set; a trailing /api or /v1 is accepted), model OllamaDefaultModel
//     unless set.
//
// Anthropic has no embeddings endpoint, so ai.ProviderAnthropic and any
// other provider are an error.
func NewEmbeddingClient(cred ai.Credential, o EmbeddingOptions) (*EmbeddingClient, error) {
	if cred.ResourceType != "" && cred.ResourceType != ai.ResourceTypeEmbedding {
		return nil, fmt.Errorf("rag: credential %q is %s, not %s", cred.Name, cred.ResourceType, ai.ResourceTypeEmbedding)
	}
	if o.Dimensions < 0 {
		return nil, fmt.Errorf("rag: credential %q: dimensions %d is negative", cred.Name, o.Dimensions)
	}
	if o.DimensionMode < DimensionsAsk || o.DimensionMode > DimensionsExact {
		return nil, fmt.Errorf("rag: unknown dimension mode %d", o.DimensionMode)
	}
	if o.BatchSize <= 0 {
		o.BatchSize = DefaultEmbeddingBatch
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultEmbeddingTimeout
	}
	c := &EmbeddingClient{name: cred.Name, provider: cred.Provider, bearer: cred.Bearer, model: cred.Model, opts: o, http: o.HTTPClient}
	if c.http == nil {
		c.http = &http.Client{}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cred.Endpoint), "/")
	switch cred.Provider {
	case ai.ProviderVoyage:
		if cred.Bearer == "" {
			return nil, fmt.Errorf("rag: credential %q has no Voyage API key", cred.Name)
		}
		if endpoint == "" {
			endpoint = VoyageEndpoint
		}
		if c.model == "" {
			c.model = VoyageDefaultModel
		}
		c.url = endpoint + "/embeddings"
		c.dimParam = "output_dimension"
	case ai.ProviderOpenAICompat:
		if endpoint == "" {
			return nil, fmt.Errorf("rag: credential %q needs an endpoint for an OpenAI-compatible embedding API", cred.Name)
		}
		if cred.Model == "" {
			return nil, fmt.Errorf("rag: credential %q needs a model tag (%s)", cred.Name, ai.TagModel)
		}
		c.url = endpoint + "/embeddings"
		c.dimParam = "dimensions"
	case ai.ProviderOllama:
		if c.model == "" {
			c.model = OllamaDefaultModel
		}
		c.url = ai.OllamaBaseURL(cred.Endpoint) + "/api/embed"
		c.dimParam = "dimensions"
	case ai.ProviderAnthropic:
		return nil, fmt.Errorf("rag: credential %q: Anthropic has no embeddings API; use a Voyage, OpenAI-compatible, or Ollama credential", cred.Name)
	case "":
		return nil, fmt.Errorf("rag: credential %q has no provider tag (%s)", cred.Name, ai.TagProvider)
	default:
		return nil, fmt.Errorf("rag: credential %q: unknown embedding provider %q", cred.Name, cred.Provider)
	}
	if o.Dimensions == 0 || o.DimensionMode == DimensionsTruncate {
		c.dimParam = ""
	}
	if u, err := url.Parse(c.url); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("rag: credential %q: the endpoint must be an http or https URL", cred.Name)
	}
	c.dims.Store(int64(o.Dimensions))
	return c, nil
}

// Embedder builds the embedding function for an embedding credential:
// NewEmbeddingClient with zero options, one text per call. Vectors are
// unit length.
func Embedder(cred ai.Credential) (chromem.EmbeddingFunc, error) {
	c, err := NewEmbeddingClient(cred, EmbeddingOptions{})
	if err != nil {
		return nil, err
	}
	return c.Func(), nil
}

// Model returns the model the client asks for, the provider's default
// when the credential names none.
func (c *EmbeddingClient) Model() string { return c.model }

// Dimensions returns the vector length: EmbeddingOptions.Dimensions when
// set, otherwise the length of the last answer, 0 before the first.
func (c *EmbeddingClient) Dimensions() int { return int(c.dims.Load()) }

// Func returns the client as a chromem embedding function, for
// Index.Collection and the rest of this package.
func (c *EmbeddingClient) Func() chromem.EmbeddingFunc {
	return func(ctx context.Context, text string) ([]float32, error) {
		vs, err := c.Embed(ctx, []string{text})
		if err != nil {
			return nil, err
		}
		return vs[0], nil
	}
}

// Embed returns one vector per text, in the order of texts, sending
// batches of at most BatchSize texts one after another. A failed batch
// fails the call; nothing is returned for the batches before it.
func (c *EmbeddingClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.opts.BatchSize {
		end := min(start+c.opts.BatchSize, len(texts))
		vs, err := c.batch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		if len(out) > 0 && len(vs[0]) != len(out[0]) {
			return nil, malformedEmbedding(fmt.Sprintf("batches came back with %d and %d dimensions", len(out[0]), len(vs[0])))
		}
		out = append(out, vs...)
	}
	return out, nil
}

// batch embeds one request's worth of texts.
func (c *EmbeddingClient) batch(ctx context.Context, texts []string) ([][]float32, error) {
	body := map[string]any{"model": c.model, "input": texts}
	if c.opts.InputType != "" && c.provider != ai.ProviderOllama {
		body["input_type"] = c.opts.InputType
	}
	if c.dimParam != "" {
		body[c.dimParam] = c.opts.Dimensions
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, errors.New("rag: embeddings: cannot encode the request")
	}
	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("rag: embeddings: cannot build the request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rag: embeddings: %w", withoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The body is not read into the error: a server may quote the
		// input in it.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &EmbeddingStatusError{Code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("rag: embeddings: reading the answer: %w", withoutURL(err))
	}
	if len(raw) > maxEmbeddingAnswer {
		return nil, malformedEmbedding("the answer is too large")
	}
	var vs [][]float32
	if c.provider == ai.ProviderOllama {
		vs, err = parseOllama(raw, len(texts))
	} else {
		vs, err = parseOpenAI(raw, len(texts))
	}
	if err != nil {
		return nil, err
	}
	return c.shape(vs)
}

// shape checks the lengths, shortens to Dimensions when asked, and scales
// every vector to unit length.
func (c *EmbeddingClient) shape(vs [][]float32) ([][]float32, error) {
	n := len(vs[0])
	for _, v := range vs {
		if len(v) == 0 {
			return nil, malformedEmbedding("an embedding is empty")
		}
		if len(v) != n {
			return nil, malformedEmbedding(fmt.Sprintf("embeddings of %d and %d dimensions in one answer", n, len(v)))
		}
	}
	want := c.opts.Dimensions
	if want > 0 && n != want {
		if n < want {
			return nil, malformedEmbedding(fmt.Sprintf("asked for %d dimensions, the model gave %d", want, n))
		}
		if c.opts.DimensionMode == DimensionsExact {
			return nil, malformedEmbedding(fmt.Sprintf("asked for %d dimensions, the server gave %d", want, n))
		}
		for i := range vs {
			vs[i] = vs[i][:want:want]
		}
		n = want
	}
	for i, v := range vs {
		if err := normalize(v); err != nil {
			return nil, malformedEmbedding(fmt.Sprintf("embedding %d: %v", i, err))
		}
	}
	c.dims.Store(int64(n))
	return vs, nil
}

// Shorten returns the first n components of v scaled back to unit length,
// which is how a Matryoshka model's embedding is shortened; v is changed
// in place. A vector of exactly n components is only normalized. A
// shorter one, or one of zero or non-finite length, is an error. The
// model gateway uses it to hold an alias to its fixed size when an
// upstream ignores the dimensions it was sent.
func Shorten(v []float32, n int) ([]float32, error) {
	if n <= 0 || len(v) < n {
		return nil, fmt.Errorf("rag: a vector of %d dimensions cannot be shortened to %d", len(v), n)
	}
	v = v[:n:n]
	if err := normalize(v); err != nil {
		return nil, fmt.Errorf("rag: %v", err)
	}
	return v, nil
}

// normalize scales v to unit length in place.
func normalize(v []float32) error {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return errors.New("its length is zero or not finite")
	}
	if math.Abs(norm-1) < 1e-6 {
		return nil
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
	return nil
}

// parseOpenAI reads {"data": [{"embedding": [...], "index": i}, ...]}.
// Items are placed by index when every index is present and distinct,
// otherwise in answer order.
func parseOpenAI(raw []byte, want int) ([][]float32, error) {
	var ans struct {
		Data *[]struct {
			Embedding []float32 `json:"embedding"`
			Index     *int      `json:"index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return nil, malformedEmbedding("the answer is not the expected JSON")
	}
	if ans.Data == nil {
		return nil, malformedEmbedding("the answer has no data list")
	}
	data := *ans.Data
	if len(data) != want {
		return nil, malformedEmbedding(fmt.Sprintf("sent %d texts, got %d embeddings", want, len(data)))
	}
	out := make([][]float32, want)
	byIndex := true
	for _, d := range data {
		if d.Index == nil || *d.Index < 0 || *d.Index >= want || out[*d.Index] != nil {
			byIndex = false
			break
		}
		out[*d.Index] = d.Embedding
	}
	if !byIndex {
		for i, d := range data {
			out[i] = d.Embedding
		}
	}
	return out, nil
}

// parseOllama reads {"embeddings": [[...], ...]}, in input order.
func parseOllama(raw []byte, want int) ([][]float32, error) {
	var ans struct {
		Embeddings *[][]float32 `json:"embeddings"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil {
		return nil, malformedEmbedding("the answer is not the expected JSON")
	}
	if ans.Embeddings == nil {
		return nil, malformedEmbedding("the answer has no embeddings list")
	}
	if len(*ans.Embeddings) != want {
		return nil, malformedEmbedding(fmt.Sprintf("sent %d texts, got %d embeddings", want, len(*ans.Embeddings)))
	}
	return *ans.Embeddings, nil
}

// EmbeddingStatusError is an embedding answer other than 200. It carries
// the status only; the body is never kept.
type EmbeddingStatusError struct {
	Code int
}

func (e *EmbeddingStatusError) Error() string {
	return fmt.Sprintf("rag: embeddings: the server answered %d %s", e.Code, http.StatusText(e.Code))
}

// ErrMalformedEmbedding is wrapped by every error about an answer that is
// not a usable set of embeddings, a vector of the wrong length included.
var ErrMalformedEmbedding = errors.New("malformed embedding answer")

func malformedEmbedding(why string) error {
	return fmt.Errorf("rag: embeddings: %w: %s", ErrMalformedEmbedding, why)
}

// withoutURL drops the request URL a *url.Error prints, keeping the cause
// (and errors.Is on it, so a deadline stays a deadline).
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
