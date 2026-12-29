package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/rag"
)

// Error types in an error answer ({"error": {"message", "type"}}, the
// OpenAI shape).
const (
	errAuthentication = "authentication_error"
	errPermission     = "permission_error"
	errNotFound       = "not_found_error"
	errInvalid        = "invalid_request_error"
	errTooLarge       = "request_too_large"
	errUpstream       = "upstream_error"
	errUnavailable    = "upstream_unavailable"
	errTimeout        = "upstream_timeout"
	errInternal       = "api_error"
	errBudget         = "budget_exceeded"
)

// anthropicErrorType is the Anthropic error type of a gateway error type,
// for the messages routes, whose clients read Anthropic's error shape.
var anthropicErrorType = map[string]string{
	errAuthentication: "authentication_error",
	errPermission:     "permission_error",
	errNotFound:       "not_found_error",
	errInvalid:        "invalid_request_error",
	errTooLarge:       "request_too_large",
	errBudget:         "rate_limit_error",
	errInFlight:       "rate_limit_error",
	errBodyTimeout:    "timeout_error",
}

// AnthropicErrorBody is the error answer of the messages routes, in
// Anthropic's shape.
type AnthropicErrorBody struct {
	Type  string      `json:"type"`
	Error ErrorDetail `json:"error"`
}

// writeCallError answers an error in the call's dialect: Anthropic's
// shape on the messages routes, the OpenAI shape elsewhere.
func (s *Server) writeCallError(w http.ResponseWriter, c *call, status int, typ, msg string) {
	if c == nil || !c.anthropic {
		writeError(w, status, typ, msg)
		return
	}
	at, ok := anthropicErrorType[typ]
	if !ok {
		at = "api_error"
	}
	writeJSON(w, status, AnthropicErrorBody{Type: "error", Error: ErrorDetail{Type: at, Message: msg}})
}

// ErrorBody is the error answer of every gateway route.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail says what went wrong: never a text, a query, a document, an
// upstream answer, a URL or a key.
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, ErrorBody{Error: ErrorDetail{Message: msg, Type: typ}})
}

// decodeBody reads a JSON body of at most MaxRequestBytes into v. It
// answers 413 or 400 itself and returns that status, or 0.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) int {
	st, _ := decodeBodyErr(w, r, v)
	switch st {
	case http.StatusRequestEntityTooLarge:
		writeError(w, st, errTooLarge, "the request body is larger than the gateway accepts")
	case http.StatusBadRequest:
		writeError(w, st, errInvalid, "the request body is not the expected JSON")
	}
	return st
}

// decodeBodyErr reads a JSON body of at most MaxRequestBytes into v and
// returns 413, 400 or 0 with the error, answering nothing.
func decodeBodyErr(w http.ResponseWriter, r *http.Request, v any) (int, error) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return http.StatusRequestEntityTooLarge, err
		}
		return http.StatusBadRequest, err
	}
	return 0, nil
}

// EmbeddingRequest is the body of POST /v1/embeddings (the OpenAI shape).
type EmbeddingRequest struct {
	// Model is an alias of type embedding.
	Model string `json:"model"`
	// Input is a string or an array of strings.
	Input json.RawMessage `json:"input"`
	// Dimensions, when set, must equal the alias's fixed size, if it has
	// one.
	Dimensions *int `json:"dimensions,omitempty"`
	// InputType is "query" or "document"; it must equal the alias's fixed
	// input type, if it has one.
	InputType string `json:"input_type,omitempty"`
	// EncodingFormat must be "float" or absent.
	EncodingFormat string `json:"encoding_format,omitempty"`
	// Provider is refused: the data policy is the alias's.
	Provider json.RawMessage `json:"provider,omitempty"`
}

// Embedding is one vector of an EmbeddingResponse.
type Embedding struct {
	Object    string          `json:"object"`
	Index     int             `json:"index"`
	Embedding json.RawMessage `json:"embedding"`
}

// TokenUsage is the usage of a gateway answer.
type TokenUsage struct {
	PromptTokens int64 `json:"prompt_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// EmbeddingResponse is the answer of POST /v1/embeddings. Model is the
// upstream's model id, never the alias: clients key stored vectors by it.
type EmbeddingResponse struct {
	Object string      `json:"object"`
	Data   []Embedding `json:"data"`
	Model  string      `json:"model"`
	Usage  TokenUsage  `json:"usage"`
}

// RerankRequest is the body of POST /v1/rerank (the Cohere and Jina
// shape that ai/rank.Client sends).
type RerankRequest struct {
	Model     string          `json:"model"`
	Query     string          `json:"query"`
	Documents []string        `json:"documents"`
	TopN      int             `json:"top_n,omitempty"`
	Provider  json.RawMessage `json:"provider,omitempty"`
}

// RerankResult is one scored document.
type RerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
}

// RerankResponse is the answer of POST /v1/rerank.
type RerankResponse struct {
	Model   string         `json:"model"`
	Results []RerankResult `json:"results"`
	Usage   TokenUsage     `json:"usage"`
}

// Model is one entry of GET /v1/models: an alias the caller may call.
type Model struct {
	// ID is the alias.
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
	// Type is TypeEmbedding or TypeRerank.
	Type string `json:"type"`
	// Model is the upstream's model id; with Dimensions it is what a client
	// keys stored vectors by.
	Model      string `json:"model"`
	Dimensions int    `json:"dimensions,omitempty"`
}

// ModelList is the answer of GET /v1/models.
type ModelList struct {
	Object string  `json:"object"`
	Data   []Model `json:"data"`
}

// call is one model call in progress, for its log line and usage record.
type call struct {
	// cat is the catalog the call resolved its alias in (pick); its
	// fallback and upstreams come from the same one.
	cat       *catalog
	start     time.Time
	caller    Caller
	alias     string
	operation string
	status    int
	outcome   string
	tokens    int64
	cost      int64
	upstream  *upstream
	model     string
	recorded  bool
	// anthropic is set on the messages routes: errors in Anthropic's shape.
	anthropic bool
	// counts are the tokens of a chat or messages call; tokens is their
	// prompt total.
	counts TokenCounts
	// served is the alias that answered: the one named, or its fallback.
	served string
	// fellBack is the kind of failure that sent the call to the fallback.
	fellBack string
	// sessionID and agentID are the client's (Claude Code's headers, or
	// ai.HeaderGatewaySession for the session).
	sessionID string
	agentID   string
	// onBehalfAccount and onBehalfUser are whom the key holder says the
	// call is made for (readOnBehalf): recorded and logged, never used to
	// decide anything.
	onBehalfAccount string
	onBehalfUser    string
	// release gives back the caller's slot among its calls in flight
	// (admit); finish calls it last.
	release func()
	// bodyBytes is the size a chat or messages body counts for in an
	// estimate (promptBytes).
	bodyBytes int64
	// estimated is set when the counts and the cost are an estimate
	// (estimate.go).
	estimated bool
	// refused is set when the upstream answered a 4xx that reached the
	// caller; errType and errField are what refusalFacts read of it.
	refused  bool
	errType  string
	errField string
}

// finish writes the call's log line and, for a call that reached the
// upstream stage, its usage record. Neither carries content.
func (s *Server) finish(r *http.Request, c *call) {
	if c.release != nil {
		// After the charge: a slot is free only once its spend counts.
		defer c.release()
	}
	latency := time.Since(c.start)
	ev := s.Logger.InfoE()
	// A 5xx, or an upstream's refusal of the request (a 4xx it answered,
	// a rate limit aside), is a warning: the gateway's own refusals, such
	// as a spent budget, stay at info.
	if c.status >= 500 || (c.refused && c.status != http.StatusTooManyRequests) {
		ev = s.Logger.WarnE()
	}
	ev = ev.Str("identity", c.caller.Identity).
		Str("account", c.caller.Account).
		Str("alias", c.alias).
		Str("operation", c.operation).
		Int("status", c.status).
		Str("outcome", outcomeOr(c.outcome)).
		Dur("latency", latency).
		Int64("tokens", c.tokens).
		Int64("costMicros", c.cost)
	if c.counts.Output > 0 {
		ev = ev.Int64("outputTokens", c.counts.Output)
	}
	if c.counts.Thinking > 0 {
		ev = ev.Int64("thinkingTokens", c.counts.Thinking)
	}
	if c.counts.WebSearches > 0 {
		ev = ev.Int64("webSearches", c.counts.WebSearches)
	}
	if c.estimated {
		ev = ev.Bool("estimated", true)
	}
	if c.errType != "" {
		ev = ev.Str("errorType", c.errType)
	}
	if c.errField != "" {
		ev = ev.Str("errorField", c.errField)
	}
	if c.served != "" && c.served != c.alias {
		ev = ev.Str("served", c.served).Str("fallbackAfter", c.fellBack)
	}
	if c.caller.KeyID != "" {
		ev = ev.Str("key", c.caller.KeyID)
	}
	if c.sessionID != "" {
		ev = ev.Str("session", c.sessionID)
	}
	if c.onBehalfAccount != "" {
		ev = ev.Str("onBehalfAccount", c.onBehalfAccount)
	}
	if c.onBehalfUser != "" {
		ev = ev.Str("onBehalfUser", c.onBehalfUser)
	}
	ev.Msg("gateway: call")
	if !c.recorded || c.upstream == nil {
		return
	}
	if c.cost > 0 {
		s.budgetCharge(c.caller, c.upstream.name, c.cost)
	}
	alias := c.alias
	if c.served != "" {
		alias = c.served
	}
	u := ai.Usage{InputTokens: c.tokens, CostMicros: c.cost}
	if c.operation == ai.OperationChat || c.operation == ai.OperationMessages {
		u = ai.Usage{
			InputTokens:      c.counts.Input,
			OutputTokens:     c.counts.Output,
			CacheReadTokens:  c.counts.CacheRead,
			CacheWriteTokens: c.counts.CacheWrite5m + c.counts.CacheWrite1h,
			ThinkingTokens:   c.counts.Thinking,
			CostMicros:       c.cost,
		}
	}
	s.rec.RecordRun(r.Context(), ai.RunRecord{
		AccountID:  c.caller.Account,
		UserID:     c.caller.Identity,
		SessionID:  c.sessionID,
		AgentID:    c.agentID,
		Provider:   c.upstream.name,
		Model:      c.model,
		Alias:      alias,
		Operation:  c.operation,
		Credential: c.upstream.cfg.Credential,
		Usage:      u,
		Estimated:  c.estimated,
		Error:      c.outcome,
		Started:    c.start,
		Duration:   latency,

		OnBehalfAccount: c.onBehalfAccount,
		OnBehalfUser:    c.onBehalfUser,
	})
}

func outcomeOr(kind string) string {
	if kind == "" {
		return "ok"
	}
	return kind
}

// policy is the provider object an alias sends to an upstream that takes
// one (OpenRouter's provider routing): the data collection policy, zdr,
// and with providers the only ones a call may be routed to, in order,
// with no fallback to others.
func policy(a Alias) map[string]any {
	p := map[string]any{"data_collection": a.DataPolicy()}
	if a.ZDR {
		p["zdr"] = true
	}
	if len(a.Providers) > 0 {
		p["order"] = append([]string(nil), a.Providers...)
		p["only"] = append([]string(nil), a.Providers...)
		p["allow_fallbacks"] = false
	}
	return p
}

// fail ends a call with an upstream failure.
func (s *Server) failCall(w http.ResponseWriter, c *call, e *callError) {
	c.status, c.outcome = e.status, e.kind
	switch {
	case e.msg != "" && e.status == http.StatusBadRequest:
		s.writeCallError(w, c, e.status, errInvalid, e.msg)
	case e.status == http.StatusServiceUnavailable && e.kind == OutcomeUnreachable:
		s.writeCallError(w, c, e.status, errUnavailable, "the upstream of this model is not available (unreachable)")
	case e.status == http.StatusServiceUnavailable:
		if e.kind == OutcomeVault {
			// Nothing is known of the key: the vault did not answer
			// (ErrKeysUnavailable), and may in a moment.
			w.Header().Set("Retry-After", unreadRetryAfter)
		}
		s.writeCallError(w, c, e.status, errUnavailable, "the upstream of this model has no usable key ("+e.kind+")")
	case e.status == http.StatusGatewayTimeout:
		s.writeCallError(w, c, e.status, errTimeout, "the upstream did not answer in time")
	case e.kind == OutcomeUpstreamAuth:
		s.writeCallError(w, c, e.status, errUpstream, "the upstream refused the gateway's key")
	case e.kind == OutcomeCanceled:
		s.writeCallError(w, c, e.status, errUpstream, "the request was canceled")
	case e.status == http.StatusInternalServerError:
		s.writeCallError(w, c, e.status, errInternal, "the gateway could not build the upstream request")
	default:
		s.writeCallError(w, c, e.status, errUpstream, "the upstream call failed ("+e.kind+")")
	}
}

// handleEmbeddings serves POST /v1/embeddings.
func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	c := &call{start: time.Now(), operation: ai.OperationEmbeddings, status: http.StatusOK}
	defer s.finish(r, c)
	c.readOnBehalf(r)
	acc, ok := s.authorize(w, r, c)
	if !ok || !s.admit(w, c) {
		return
	}
	var req EmbeddingRequest
	if !s.readModelBody(w, r, c, &req) {
		return
	}
	alias, ok := s.pick(w, c, acc, req.Model, TypeEmbedding)
	if !ok {
		return
	}
	bad := func(msg string) {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		writeError(w, c.status, errInvalid, msg)
	}
	inputs, msg := parseInput(req.Input)
	if msg != "" {
		bad(msg)
		return
	}
	if len(req.Provider) > 0 && !bytes.Equal(bytes.TrimSpace(req.Provider), []byte("null")) {
		bad("provider is set by the gateway from the model's data policy")
		return
	}
	if req.EncodingFormat != "" && req.EncodingFormat != "float" {
		bad("encoding_format must be float")
		return
	}
	dims := alias.Dimensions
	if req.Dimensions != nil {
		switch {
		case *req.Dimensions < 0:
			bad("dimensions must not be negative")
			return
		case alias.Dimensions != 0 && *req.Dimensions != alias.Dimensions:
			bad("dimensions differs from the size this model is fixed at")
			return
		case alias.Dimensions == 0:
			dims = *req.Dimensions
		}
	}
	inputType := alias.InputType
	if req.InputType != "" {
		switch {
		case req.InputType != InputTypeQuery && req.InputType != InputTypeDocument:
			bad("input_type must be query or document")
			return
		case alias.InputType != "" && req.InputType != alias.InputType:
			bad("input_type differs from the input type this model is fixed at")
			return
		case alias.InputType == "":
			inputType = req.InputType
		}
	}

	c.recorded = true
	tries := s.triesOf(c.cat, c.alias, alias)
	for i, t := range tries {
		up := t.up
		c.upstream, c.model, c.served = up, t.alias.Model, t.name
		res, e := s.embedOnce(r.Context(), up, t.alias, inputs, dims, inputType)
		if e != nil {
			if i < len(tries)-1 && fallbackable(e) {
				c.fellBack = e.kind
				continue
			}
			s.failCall(w, c, e)
			return
		}
		c.tokens, c.cost = res.tokens, res.cost
		up.noteResult("")
		writeJSON(w, http.StatusOK, EmbeddingResponse{
			Object: "list",
			Data:   res.data,
			Model:  t.alias.Model,
			Usage:  TokenUsage{PromptTokens: c.tokens, TotalTokens: max(c.tokens, res.total)},
		})
		return
	}
}

// callResult is what one upstream answered for an embeddings or rerank
// call.
type callResult struct {
	data    []Embedding
	results []RerankResult
	tokens  int64
	total   int64
	cost    int64
}

// priced is the cost of a call: the upstream's own, when it reported one,
// else the alias's prices for the tokens and the call.
func priced(a Alias, u *upstreamUsage, tokens int64) int64 {
	if u.reportsCost() {
		return u.costMicros()
	}
	return a.Prices.Rates().Cost(TokenCounts{Input: tokens})
}

// embedOnce sends an embeddings call to one alias's upstream and checks
// the answer: the vectors in input order, at the asked size.
func (s *Server) embedOnce(ctx context.Context, up *upstream, alias Alias, inputs []string, dims int, inputType string) (callResult, *callError) {
	malformed := func() (callResult, *callError) {
		up.noteResult(OutcomeMalformed)
		return callResult{}, &callError{status: http.StatusBadGateway, kind: OutcomeMalformed}
	}
	if cloudKind(up.cfg.Kind) {
		out, tokens, e := s.cloudEmbed(ctx, up, alias, inputs, dims, inputType)
		if e != nil {
			return callResult{}, e
		}
		ok := true
		if dims > 0 {
			out, ok = fitDimensions(out, dims)
		}
		if !ok {
			return malformed()
		}
		return callResult{data: out, tokens: tokens, total: tokens, cost: priced(alias, nil, tokens)}, nil
	}
	body := map[string]any{"model": alias.Model, "input": inputs, "encoding_format": "float"}
	if dims > 0 {
		body["dimensions"] = dims
	}
	if inputType != "" {
		body["input_type"] = inputType
	}
	if up.cfg.SendsProviderPolicy() {
		body["provider"] = policy(alias)
	}
	var ans struct {
		Data *[]struct {
			Index     *int            `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
		Usage *upstreamUsage `json:"usage"`
	}
	if e := s.post(ctx, up, "/embeddings", body, &ans); e != nil {
		return callResult{}, e
	}
	out, ok := placeEmbeddings(ans.Data, len(inputs))
	if ok && dims > 0 {
		out, ok = fitDimensions(out, dims)
	}
	if !ok {
		return malformed()
	}
	tokens := ans.Usage.tokens()
	return callResult{data: out, tokens: tokens, total: ans.Usage.totalOrZero(), cost: priced(alias, ans.Usage, tokens)}, nil
}

func (u *upstreamUsage) totalOrZero() int64 {
	if u == nil {
		return 0
	}
	return u.TotalTokens
}

// parseInput reads input as a string or an array of strings.
func parseInput(raw json.RawMessage) ([]string, string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, "input is required"
	}
	var one string
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, "input must be a string or an array of strings"
		}
		return []string{one}, ""
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, "input must be a string or an array of strings"
	}
	if len(many) == 0 {
		return nil, "input must not be empty"
	}
	if len(many) > MaxInputs {
		return nil, "input has more texts than the gateway accepts in one call (1000)"
	}
	return many, ""
}

// placeEmbeddings checks an upstream's data list and puts it in input
// order: by index when every index is present and distinct, otherwise in
// answer order. Every embedding must be a JSON array.
func placeEmbeddings(data *[]struct {
	Index     *int            `json:"index"`
	Embedding json.RawMessage `json:"embedding"`
}, want int) ([]Embedding, bool) {
	if data == nil || len(*data) != want {
		return nil, false
	}
	out := make([]Embedding, want)
	byIndex := true
	seen := make([]bool, want)
	for _, d := range *data {
		if d.Index == nil || *d.Index < 0 || *d.Index >= want || seen[*d.Index] {
			byIndex = false
			break
		}
		seen[*d.Index] = true
	}
	for i, d := range *data {
		e := bytes.TrimSpace(d.Embedding)
		if len(e) < 2 || e[0] != '[' {
			return nil, false
		}
		pos := i
		if byIndex {
			pos = *d.Index
		}
		out[pos] = Embedding{Object: "embedding", Index: pos, Embedding: e}
	}
	return out, true
}

// fitDimensions holds the answer to the size the call asked for, which
// for an alias with fixed dimensions is a guarantee: an upstream that
// ignored dimensions and answered longer vectors has each cut to its first
// dims components and scaled back to unit length (rag.Shorten); a shorter
// vector fails the call. A vector of the right size passes unchanged.
func fitDimensions(in []Embedding, dims int) ([]Embedding, bool) {
	for i := range in {
		var v []float32
		if err := json.Unmarshal(in[i].Embedding, &v); err != nil {
			return nil, false
		}
		if len(v) == dims {
			continue
		}
		short, err := rag.Shorten(v, dims)
		if err != nil {
			return nil, false
		}
		raw, err := json.Marshal(short)
		if err != nil {
			return nil, false
		}
		in[i].Embedding = raw
	}
	return in, true
}

// handleRerank serves POST /v1/rerank.
func (s *Server) handleRerank(w http.ResponseWriter, r *http.Request) {
	c := &call{start: time.Now(), operation: ai.OperationRerank, status: http.StatusOK}
	defer s.finish(r, c)
	c.readOnBehalf(r)
	acc, ok := s.authorize(w, r, c)
	if !ok || !s.admit(w, c) {
		return
	}
	var req RerankRequest
	if !s.readModelBody(w, r, c, &req) {
		return
	}
	alias, ok := s.pick(w, c, acc, req.Model, TypeRerank)
	if !ok {
		return
	}
	bad := func(msg string) {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		writeError(w, c.status, errInvalid, msg)
	}
	switch {
	case len(req.Provider) > 0 && !bytes.Equal(bytes.TrimSpace(req.Provider), []byte("null")):
		bad("provider is set by the gateway from the model's data policy")
		return
	case req.Query == "":
		bad("query is required")
		return
	case len(req.Documents) == 0:
		bad("documents must not be empty")
		return
	case len(req.Documents) > MaxDocuments:
		bad("documents has more entries than the gateway accepts in one call (1000)")
		return
	case req.TopN < 0:
		bad("top_n must not be negative")
		return
	}
	topN := req.TopN
	if topN == 0 || topN > len(req.Documents) {
		topN = len(req.Documents)
	}

	c.recorded = true
	tries := s.triesOf(c.cat, c.alias, alias)
	for i, t := range tries {
		up := t.up
		c.upstream, c.model, c.served = up, t.alias.Model, t.name
		res, e := s.rerankOnce(r.Context(), up, t.alias, req.Query, req.Documents, topN)
		if e != nil {
			if i < len(tries)-1 && fallbackable(e) {
				c.fellBack = e.kind
				continue
			}
			s.failCall(w, c, e)
			return
		}
		c.tokens, c.cost = res.tokens, res.cost
		up.noteResult("")
		writeJSON(w, http.StatusOK, RerankResponse{
			Model:   t.alias.Model,
			Results: res.results,
			Usage:   TokenUsage{PromptTokens: c.tokens, TotalTokens: max(c.tokens, res.total)},
		})
		return
	}
}

// rerankOnce sends a rerank call to one alias's upstream and checks the
// answer: at most topN results, best first.
func (s *Server) rerankOnce(ctx context.Context, up *upstream, alias Alias, query string, docs []string, topN int) (callResult, *callError) {
	if cloudKind(up.cfg.Kind) {
		results, e := s.cloudRerank(ctx, up, alias, query, docs, topN)
		if e != nil {
			return callResult{}, e
		}
		return callResult{results: results, cost: priced(alias, nil, 0)}, nil
	}
	body := map[string]any{"model": alias.Model, "query": query, "documents": docs, "top_n": topN}
	if up.cfg.SendsProviderPolicy() {
		body["provider"] = policy(alias)
	}
	var ans struct {
		Results *[]struct {
			Index          *int     `json:"index"`
			RelevanceScore *float64 `json:"relevance_score"`
		} `json:"results"`
		Usage *upstreamUsage `json:"usage"`
	}
	if e := s.post(ctx, up, "/rerank", body, &ans); e != nil {
		return callResult{}, e
	}
	results, ok := checkResults(ans.Results, len(docs))
	if !ok {
		up.noteResult(OutcomeMalformed)
		return callResult{}, &callError{status: http.StatusBadGateway, kind: OutcomeMalformed}
	}
	if len(results) > topN {
		results = results[:topN]
	}
	tokens := ans.Usage.tokens()
	return callResult{results: results, tokens: tokens, total: ans.Usage.totalOrZero(), cost: priced(alias, ans.Usage, tokens)}, nil
}

// checkResults validates a rerank answer: every result has an index in
// range, seen once, and a finite score. They are sorted best first. The
// documents an upstream may echo are never read.
func checkResults(in *[]struct {
	Index          *int     `json:"index"`
	RelevanceScore *float64 `json:"relevance_score"`
}, n int) ([]RerankResult, bool) {
	if in == nil {
		return nil, false
	}
	out := make([]RerankResult, 0, len(*in))
	seen := make(map[int]bool, len(*in))
	for _, r := range *in {
		if r.Index == nil || r.RelevanceScore == nil {
			return nil, false
		}
		i, score := *r.Index, *r.RelevanceScore
		if i < 0 || i >= n || seen[i] || math.IsNaN(score) || math.IsInf(score, 0) {
			return nil, false
		}
		seen[i] = true
		out = append(out, RerankResult{Index: i, RelevanceScore: score})
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].RelevanceScore > out[b].RelevanceScore })
	return out, true
}

// handleModels serves GET /v1/models: the aliases the caller may call.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromRequest(w, r)
	if !ok {
		return
	}
	acc, err := s.accessOf(caller)
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: reading grants")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its grants")
		return
	}
	if !acc.granted {
		writeError(w, http.StatusForbidden, errPermission, "this identity has no grant on the gateway")
		return
	}
	list := ModelList{Object: "list", Data: []Model{}}
	cat := s.catalog()
	for _, name := range sortedKeys(cat.cfg.Aliases) {
		if !acc.allows(name) {
			continue
		}
		a := cat.cfg.Aliases[name]
		list.Data = append(list.Data, Model{ID: name, Object: "model", OwnedBy: "gateway", Type: a.Type, Model: a.Model, Dimensions: a.Dimensions})
	}
	writeJSON(w, http.StatusOK, list)
}
