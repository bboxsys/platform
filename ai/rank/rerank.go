package rank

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
	"sort"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai"
)

// Reranker scores documents against a query. Callers depend on this
// interface, so a test can hand them a fake instead of a Client.
type Reranker interface {
	// Rerank returns the documents most relevant to query, best first, as
	// positions in documents with their scores: at most topN of them, or
	// all when topN is zero or less. It may return fewer than asked (a
	// server can leave documents out); Reorder places the rest. No
	// documents is no results and no request.
	Rerank(ctx context.Context, query string, documents []string, topN int) ([]Relevance, error)
}

// Relevance is one reranked document.
type Relevance struct {
	// Index is the document's position in the slice passed to Rerank.
	Index int
	// Score is the model's relevance score; higher is more relevant. Its
	// scale depends on the model.
	Score float64
}

// Reorder returns the order of n documents after a rerank: the reranked
// positions first, as results lists them, then every other position in
// its original order. Positions out of range or repeated in results are
// skipped, so the answer is always a permutation of 0..n-1.
func Reorder(n int, results []Relevance) []int {
	out := make([]int, 0, n)
	seen := make([]bool, n)
	for _, r := range results {
		if r.Index < 0 || r.Index >= n || seen[r.Index] {
			continue
		}
		seen[r.Index] = true
		out = append(out, r.Index)
	}
	for i := 0; i < n; i++ {
		if !seen[i] {
			out = append(out, i)
		}
	}
	return out
}

const (
	// DefaultTimeout bounds one rerank request.
	DefaultTimeout = 30 * time.Second
	// maxAnswerBytes bounds the answer read from the server. An answer is
	// an index and a score per document, so this is generous; it is the
	// guard against a server that echoes documents back.
	maxAnswerBytes = 16 << 20
)

// ClientOptions configure NewClient.
type ClientOptions struct {
	// Timeout bounds one request; zero means DefaultTimeout. The context
	// passed to Rerank still applies.
	Timeout time.Duration
	// HTTPClient sends the requests; nil means a new client without a
	// timeout of its own (Timeout is applied through the context).
	HTTPClient *http.Client
}

// Client is a Reranker over HTTP. It posts
//
//	{"model": ..., "query": ..., "documents": [...], "top_n": n}
//
// to {endpoint}/rerank with the credential's key as a bearer, and reads
//
//	{"results": [{"index": i, "relevance_score": s}, ...]}
//
// which is the shape Cohere and Jina define and LiteLLM's /rerank,
// llama.cpp's server (started with --reranking) and vLLM serve. LiteLLM
// and llama.cpp answer the same route with and without /v1, so the
// endpoint may be either base. An endpoint that already ends in /rerank
// is used as it is.
//
// Errors name the status, the kind of malformed answer, or the transport
// failure; they never carry the query, a document, the server's answer
// body, or the key.
type Client struct {
	url    string
	model  string
	bearer string
	http   *http.Client
	limit  time.Duration
}

var _ Reranker = (*Client)(nil)

// NewClient builds a reranker from a vault credential. The credential's
// resource type is ai.ResourceTypeRerank (or empty, for a credential built
// in code); its provider is ai.ProviderOpenAICompat or empty; its endpoint
// and model are required; its bearer is optional, for a local server.
func NewClient(cred ai.Credential, o ClientOptions) (*Client, error) {
	if cred.ResourceType != "" && cred.ResourceType != ai.ResourceTypeRerank {
		return nil, fmt.Errorf("rank: credential %q is %s, not %s", cred.Name, cred.ResourceType, ai.ResourceTypeRerank)
	}
	if cred.Provider != "" && cred.Provider != ai.ProviderOpenAICompat {
		return nil, fmt.Errorf("rank: credential %q: unknown rerank provider %q (use %s)", cred.Name, cred.Provider, ai.ProviderOpenAICompat)
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cred.Endpoint), "/")
	if endpoint == "" {
		return nil, fmt.Errorf("rank: credential %q needs an endpoint", cred.Name)
	}
	if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("rank: credential %q: the endpoint must be an http or https URL", cred.Name)
	}
	if strings.TrimSpace(cred.Model) == "" {
		return nil, fmt.Errorf("rank: credential %q needs a model tag (%s)", cred.Name, ai.TagModel)
	}
	if !strings.HasSuffix(endpoint, "/rerank") {
		endpoint += "/rerank"
	}
	c := &Client{url: endpoint, model: strings.TrimSpace(cred.Model), bearer: cred.Bearer, http: o.HTTPClient, limit: o.Timeout}
	if c.http == nil {
		c.http = &http.Client{}
	}
	if c.limit <= 0 {
		c.limit = DefaultTimeout
	}
	return c, nil
}

// Model returns the model the client asks for.
func (c *Client) Model() string { return c.model }

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type rerankAnswer struct {
	Results *[]struct {
		Index          *int     `json:"index"`
		RelevanceScore *float64 `json:"relevance_score"`
	} `json:"results"`
}

// Rerank implements Reranker. The answer is checked before it is used: an
// index out of range or repeated, a missing score, or a missing results
// list is an error, never a partial guess. Results are sorted by score
// (the servers sort, but nothing requires it) and cut to topN.
func (c *Client) Rerank(ctx context.Context, query string, documents []string, topN int) ([]Relevance, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("rank: rerank: the query is empty")
	}
	if topN <= 0 || topN > len(documents) {
		topN = len(documents)
	}
	body, err := json.Marshal(rerankRequest{Model: c.model, Query: query, Documents: documents, TopN: topN})
	if err != nil {
		return nil, errors.New("rank: rerank: cannot encode the request")
	}
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("rank: rerank: cannot build the request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rank: rerank: %w", transportError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The body is not read into the error: a server may quote the
		// request in it.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &StatusError{Code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return nil, fmt.Errorf("rank: rerank: reading the answer: %w", transportError(err))
	}
	if len(raw) > maxAnswerBytes {
		return nil, malformed("the answer is too large")
	}
	var ans rerankAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		return nil, malformed("the answer is not the expected JSON")
	}
	if ans.Results == nil {
		return nil, malformed("the answer has no results list")
	}
	out := make([]Relevance, 0, len(*ans.Results))
	seen := make(map[int]bool, len(*ans.Results))
	for _, r := range *ans.Results {
		if r.Index == nil || r.RelevanceScore == nil {
			return nil, malformed("a result lacks its index or relevance_score")
		}
		i, s := *r.Index, *r.RelevanceScore
		if i < 0 || i >= len(documents) {
			return nil, malformed(fmt.Sprintf("result index %d is outside the %d documents", i, len(documents)))
		}
		if seen[i] {
			return nil, malformed(fmt.Sprintf("result index %d appears twice", i))
		}
		if math.IsNaN(s) || math.IsInf(s, 0) {
			return nil, malformed(fmt.Sprintf("result index %d has no finite score", i))
		}
		seen[i] = true
		out = append(out, Relevance{Index: i, Score: s})
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Score != out[b].Score {
			return out[a].Score > out[b].Score
		}
		return out[a].Index < out[b].Index
	})
	if len(out) > topN {
		out = out[:topN]
	}
	return out, nil
}

// StatusError is a rerank answer other than 200. It carries the status
// only; the body is never kept.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("rank: rerank: the server answered %d %s", e.Code, http.StatusText(e.Code))
}

// ErrMalformed is wrapped by every error about an answer that is not a
// valid rerank result.
var ErrMalformed = errors.New("malformed rerank answer")

func malformed(why string) error {
	return fmt.Errorf("rank: rerank: %w: %s", ErrMalformed, why)
}

// transportError drops the request URL a *url.Error prints, keeping the
// cause (and errors.Is on it, so a deadline stays a deadline).
func transportError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
