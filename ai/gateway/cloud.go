package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Bedrock and Vertex upstreams. The gateway's routes are translated to
// each cloud's API and back here; callers see no difference. Neither cloud
// reports a cost: calls are priced from the alias's prices.

// OutcomeCredential is a cloud credential that does not parse: not a
// Bedrock API key or access key, not a Google service account or
// authorized user JSON. The call fails with 502 and the alias's fallback
// applies.
const OutcomeCredential = "credential"

const (
	// bedrockService is SigV4's signing name of both Bedrock hosts.
	bedrockService = "bedrock"
	// bedrockAnthropicVersion and vertexAnthropicVersion are the
	// anthropic_version each cloud wants in an Anthropic body.
	bedrockAnthropicVersion = "bedrock-2023-05-31"
	vertexAnthropicVersion  = "vertex-2023-10-16"
	// cloudPlatformScope is the OAuth scope of a Vertex token.
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// eventStreamType is the content type of Bedrock's streamed answers.
	eventStreamType = "application/vnd.amazon.eventstream"
)

// Batches: how many texts or documents one upstream request carries, and
// how many requests of one call run at once.
const (
	cohereBatch  = 96  // Cohere Embed's texts per request
	vertexBatch  = 16  // Vertex text embeddings per request (20,000 tokens at most)
	geminiBatch  = 1   // gemini-embedding takes one text per request
	rankBatch    = 200 // Discovery Engine's records per request
	cloudWorkers = 4   // requests of one call in flight
	titanWorkers = 8   // Titan takes one text per request
)

// cloudBases are a cloud upstream's two bases: the model runtime, and the
// rerank host (Bedrock's agent runtime, Google's Discovery Engine). A
// base_url replaces both.
func cloudBases(u Upstream) (runtime, rank string) {
	if b := strings.TrimRight(strings.TrimSpace(u.BaseURL), "/"); b != "" {
		return b, b
	}
	switch u.Kind {
	case KindBedrock:
		return "https://bedrock-runtime." + u.Region + ".amazonaws.com",
			"https://bedrock-agent-runtime." + u.Region + ".amazonaws.com"
	case KindVertex:
		host := u.Location + "-aiplatform.googleapis.com"
		if u.Location == "global" {
			host = "aiplatform.googleapis.com"
		}
		return "https://" + host, "https://discoveryengine.googleapis.com"
	}
	return "", ""
}

// ---- Credentials --------------------------------------------------------

// bedrockCredential is a Bedrock credential: an API key sent as a bearer,
// or an access key whose calls are signed with SigV4.
type bedrockCredential struct {
	apiKey string
	keys   aws.Credentials
}

// parseBedrockCredential reads a vault value: a bare Bedrock API key,
// {"api_key"}, or {"access_key_id", "secret_access_key",
// "session_token"?}. Its failure never says why: the value is a secret.
func parseBedrockCredential(v string) (bedrockCredential, bool) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "{") {
		if !tokenLike(v) {
			return bedrockCredential{}, false
		}
		return bedrockCredential{apiKey: v}, true
	}
	var j struct {
		APIKey          string `json:"api_key"`
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		SessionToken    string `json:"session_token"`
	}
	if json.Unmarshal([]byte(v), &j) != nil {
		return bedrockCredential{}, false
	}
	switch {
	case j.APIKey != "" && j.AccessKeyID == "" && j.SecretAccessKey == "" && j.SessionToken == "":
		if !tokenLike(j.APIKey) {
			return bedrockCredential{}, false
		}
		return bedrockCredential{apiKey: j.APIKey}, true
	case j.APIKey == "" && tokenLike(j.AccessKeyID) && tokenLike(j.SecretAccessKey) &&
		(j.SessionToken == "" || tokenLike(j.SessionToken)):
		return bedrockCredential{keys: aws.Credentials{
			AccessKeyID: j.AccessKeyID, SecretAccessKey: j.SecretAccessKey, SessionToken: j.SessionToken,
		}}, true
	}
	return bedrockCredential{}, false
}

// tokenLike reports whether s is a non-empty run of printable ASCII
// without blanks, as keys and tokens are.
func tokenLike(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// vertexCredential is what the gateway needs to know of a Google
// credentials JSON besides the token source google builds from it.
type vertexCredential struct {
	typ google.CredentialsType
	// quotaProject is the project billed for the calls: the JSON's
	// quota_project_id, else the upstream's project for an authorized
	// user (Google refuses some APIs to user credentials without one).
	quotaProject string
}

// parseVertexCredential checks a Google credentials JSON: a service
// account key or an authorized user (gcloud's application default
// credentials), with every field the token exchange needs. Other types,
// external accounts above all, are refused: they make the gateway call
// URLs or run commands the JSON names.
func parseVertexCredential(v, project string) (vertexCredential, bool) {
	var j struct {
		Type           string `json:"type"`
		ClientEmail    string `json:"client_email"`
		PrivateKey     string `json:"private_key"`
		ClientID       string `json:"client_id"`
		ClientSecret   string `json:"client_secret"`
		RefreshToken   string `json:"refresh_token"`
		TokenURI       string `json:"token_uri"`
		QuotaProjectID string `json:"quota_project_id"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(v)), &j) != nil {
		return vertexCredential{}, false
	}
	if j.TokenURI != "" {
		u, err := url.Parse(j.TokenURI)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return vertexCredential{}, false
		}
	}
	c := vertexCredential{quotaProject: j.QuotaProjectID}
	switch google.CredentialsType(j.Type) {
	case google.ServiceAccount:
		if j.ClientEmail == "" || !parsesAsPrivateKey(j.PrivateKey) {
			return vertexCredential{}, false
		}
		c.typ = google.ServiceAccount
	case google.AuthorizedUser:
		if j.ClientID == "" || j.ClientSecret == "" || j.RefreshToken == "" {
			return vertexCredential{}, false
		}
		c.typ = google.AuthorizedUser
		if c.quotaProject == "" {
			c.quotaProject = project
		}
	default:
		return vertexCredential{}, false
	}
	return c, true
}

// parsesAsPrivateKey reports whether s is a PEM private key, PKCS #8 or
// PKCS #1, as a service account key file holds one.
func parsesAsPrivateKey(s string) bool {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return false
	}
	if _, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		return true
	}
	_, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	return err == nil
}

// credentialProblem says whether a cloud upstream's stored value parses,
// for the upstreams view: OutcomeCredential when it does not.
func credentialProblem(up *upstream, value string) string {
	switch up.cfg.Kind {
	case KindBedrock:
		if _, ok := parseBedrockCredential(value); !ok {
			return OutcomeCredential
		}
	case KindVertex:
		if _, ok := parseVertexCredential(value, up.cfg.Project); !ok {
			return OutcomeCredential
		}
	}
	return ""
}

// tokenCache keeps a vertex upstream's token source: google's, which
// caches the access token and mints a new one when it is about to expire.
// It is built again when the credential changes.
type tokenCache struct {
	mu   sync.Mutex
	sum  [sha256.Size]byte
	ts   oauth2.TokenSource
	cred vertexCredential
}

// vertexToken returns an access token for the credential value.
func (s *Server) vertexToken(up *upstream, value string) (string, vertexCredential, *callError) {
	sum := sha256.Sum256([]byte(value))
	tc := &up.tokens
	tc.mu.Lock()
	if tc.ts == nil || tc.sum != sum {
		cred, ok := parseVertexCredential(value, up.cfg.Project)
		if !ok {
			tc.mu.Unlock()
			return "", vertexCredential{}, &callError{status: http.StatusBadGateway, kind: OutcomeCredential}
		}
		// The token exchange goes through the upstream's client, bounded
		// by its timeout; the context lives as long as the source.
		client := &http.Client{Transport: up.http.Transport, Timeout: up.timeout, CheckRedirect: noRedirects}
		ctx := context.WithValue(context.Background(), oauth2.HTTPClient, client)
		creds, err := google.CredentialsFromJSONWithTypeAndParams(ctx, []byte(value), cred.typ,
			google.CredentialsParams{Scopes: []string{cloudPlatformScope}})
		if err != nil {
			tc.mu.Unlock()
			return "", vertexCredential{}, &callError{status: http.StatusBadGateway, kind: OutcomeCredential}
		}
		tc.ts, tc.sum, tc.cred = creds.TokenSource, sum, cred
	}
	ts, cred := tc.ts, tc.cred
	tc.mu.Unlock()
	tok, err := ts.Token()
	if err != nil {
		return "", cred, tokenError(err)
	}
	if !tokenLike(tok.AccessToken) {
		return "", cred, &callError{status: http.StatusBadGateway, kind: OutcomeMalformed}
	}
	return tok.AccessToken, cred, nil
}

// tokenError classifies a failed token exchange without its text, which
// quotes the token endpoint's answer. A refused grant (a revoked refresh
// token, a deleted key) is about the gateway's credential: upstream_auth.
func tokenError(err error) *callError {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.Response != nil {
		code := re.Response.StatusCode
		if code >= 400 && code < 500 {
			return &callError{status: http.StatusBadGateway, kind: OutcomeUpstreamAuth}
		}
		return &callError{status: http.StatusBadGateway, kind: fmt.Sprintf("%s%d", outcomeStatusPrefix, code)}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &callError{status: http.StatusGatewayTimeout, kind: OutcomeTimeout}
	}
	return &callError{status: http.StatusBadGateway, kind: OutcomeUnreachable}
}

// authorizeCloud signs in a request to a cloud upstream with the vault
// value: a bearer (a Bedrock API key, a Vertex access token) or a SigV4
// signature over the request and its body, so it runs after every other
// header is set. No error carries the value.
func (s *Server) authorizeCloud(ctx context.Context, up *upstream, value string, req *http.Request, body []byte) *callError {
	switch up.cfg.Kind {
	case KindBedrock:
		cred, ok := parseBedrockCredential(value)
		if !ok {
			return &callError{status: http.StatusBadGateway, kind: OutcomeCredential}
		}
		if cred.apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+cred.apiKey)
			return nil
		}
		sum := sha256.Sum256(body)
		if err := v4.NewSigner().SignHTTP(ctx, cred.keys, req, hex.EncodeToString(sum[:]), bedrockService, up.cfg.Region, s.now()); err != nil {
			return &callError{status: http.StatusBadGateway, kind: OutcomeCredential}
		}
	case KindVertex:
		tok, cred, e := s.vertexToken(up, value)
		if e != nil {
			return e
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if cred.quotaProject != "" {
			req.Header.Set("X-Goog-User-Project", cred.quotaProject)
		}
	}
	return nil
}

// ---- Paths ----------------------------------------------------------------

// awsEscape escapes a path segment as the AWS SDKs do: everything but the
// unreserved characters, so a model id's ':' and an ARN's '/' stay in one
// segment. SigV4 then escapes the escaped path once more, as AWS expects.
func awsEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// bedrockModelURL is the InvokeModel URL of a model; stream selects
// InvokeModelWithResponseStream.
func bedrockModelURL(up *upstream, model string, stream bool) string {
	action := "/invoke"
	if stream {
		action = "/invoke-with-response-stream"
	}
	return up.base + "/model/" + awsEscape(model) + action
}

// vertexLocation is the path of the upstream's project and location.
func vertexLocation(up *upstream) string {
	return "/v1/projects/" + url.PathEscape(up.cfg.Project) + "/locations/" + url.PathEscape(up.cfg.Location)
}

// vertexModelURL is the URL of a publisher model's method, for example
// :predict or :rawPredict.
func vertexModelURL(up *upstream, publisher, model, method string) string {
	return up.base + vertexLocation(up) + "/publishers/" + publisher + "/models/" + url.PathEscape(model) + method
}

// cloudChatURL is the OpenAI-compatible chat completions URL of a cloud.
func cloudChatURL(up *upstream) string {
	if up.cfg.Kind == KindVertex {
		return up.base + vertexLocation(up) + "/endpoints/openapi/chat/completions"
	}
	return up.base + "/openai/v1/chat/completions"
}

// cloudChatModel is the model a cloud's chat endpoint is sent: Vertex
// wants it with its publisher, google/ unless it names one.
func cloudChatModel(up *upstream, model string) string {
	if up.cfg.Kind == KindVertex && !strings.Contains(model, "/") {
		return "google/" + model
	}
	return model
}

// ---- Messages -------------------------------------------------------------

// cloudMessages builds a messages call for a cloud: the Anthropic body
// less model (and on Bedrock less stream, which the URL says), with the
// cloud's anthropic_version. The betas of the caller's anthropic-beta
// headers go into the body's anthropic_beta (cloudBody), and a top-level
// cache_control is moved onto the last content block. Vertex also gets
// the whole list as its anthropic-beta header: it enables a beta that
// changes the request's shape (compact-2026-01-12 and its
// context_management) only from the header, and refuses the field
// otherwise. No other request header goes to a cloud.
func cloudMessages(up *upstream, a Alias, raw []byte, stream bool, betas []string) (*outbound, *callError) {
	hdr := http.Header{}
	var target string
	var body []byte
	var err error
	switch up.cfg.Kind {
	case KindBedrock:
		target = bedrockModelURL(up, a.Model, stream)
		body, err = cloudBody(raw, []string{"model", "stream"}, bedrockAnthropicVersion, betas)
		if stream {
			hdr.Set("X-Amzn-Bedrock-Accept", "application/json")
		} else {
			hdr.Set("Accept", "application/json")
		}
	default:
		method := ":rawPredict"
		if stream {
			method = ":streamRawPredict"
		}
		target = vertexModelURL(up, "anthropic", a.Model, method)
		var all []string
		body, all, err = cloudBodyBetas(raw, []string{"model"}, vertexAnthropicVersion, betas)
		if len(all) > 0 {
			hdr.Set("Anthropic-Beta", strings.Join(all, ","))
		}
	}
	if errors.Is(err, errBetaShape) {
		return nil, &callError{status: http.StatusBadRequest, kind: "bad_request", msg: "anthropic_beta must be an array of strings"}
	}
	if err != nil {
		return nil, &callError{status: http.StatusBadRequest, kind: "bad_request"}
	}
	return &outbound{url: target, body: body, hdr: hdr}, nil
}

// headerBetas are the values of the anthropic-beta headers, split at
// commas and trimmed, without empty values or repeats, in their order.
func headerBetas(h http.Header) []string {
	var out []string
	for _, v := range h.Values("Anthropic-Beta") {
		for _, b := range strings.Split(v, ",") {
			out = appendBeta(out, strings.TrimSpace(b))
		}
	}
	return out
}

// appendBeta appends a beta unless it is empty or already there.
func appendBeta(list []string, b string) []string {
	if b == "" || slices.Contains(list, b) {
		return list
	}
	return append(list, b)
}

var errBetaShape = errors.New("anthropic_beta is not an array of strings")

// cloudBody is a messages body as a cloud takes it. The top-level keys in
// drop and anthropic_version go; anthropic_beta, when the body or betas
// carry any, is the body's values then the headers' not already there;
// anthropic_version is set last; fallbacks and the server-side-fallback
// betas, which no cloud offers, are left out (cloudOnlyBeta). A top-level
// cache_control is removed and put on the last content block of the last
// message when that block has
// none (a string content first becomes one text block): the clouds take
// the breakpoint on a block. Every other value keeps its bytes. A body
// anthropic_beta that is not an array of strings is errBetaShape.
func cloudBody(raw []byte, drop []string, version string, betas []string) ([]byte, error) {
	body, _, err := cloudBodyBetas(raw, drop, version, betas)
	return body, err
}

// cloudBodyBetas is cloudBody that also answers the betas the body's
// anthropic_beta ends with, nil when it has none.
func cloudBodyBetas(raw []byte, drop []string, version string, betas []string) ([]byte, []string, error) {
	type field struct {
		key string
		val json.RawMessage
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, nil, errors.New("not a JSON object")
	}
	var (
		fields       []field
		bodyBetas    []string
		hasBetas     bool
		cacheControl json.RawMessage
	)
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, nil, err
		}
		switch {
		case k == "anthropic_version" || slices.Contains(drop, k) || k == "fallbacks":
		case k == "anthropic_beta":
			var list []string
			if json.Unmarshal(v, &list) != nil || list == nil {
				return nil, nil, errBetaShape
			}
			hasBetas = true
			for _, b := range list {
				if !cloudOnlyBeta(b) {
					bodyBetas = appendBeta(bodyBetas, b)
				}
			}
		case k == "cache_control":
			cacheControl = v
		default:
			fields = append(fields, field{k, v})
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, nil, err
	}
	if cacheControl != nil && !bytes.Equal(bytes.TrimSpace(cacheControl), []byte("null")) {
		for i := range fields {
			if fields[i].key == "messages" {
				if moved, ok := cacheOnLastBlock(fields[i].val, cacheControl); ok {
					fields[i].val = moved
				}
			}
		}
	}
	for _, b := range betas {
		if !cloudOnlyBeta(b) {
			bodyBetas = appendBeta(bodyBetas, b)
		}
	}
	if hasBetas || len(bodyBetas) > 0 {
		if bodyBetas == nil {
			bodyBetas = []string{}
		}
		v, _ := json.Marshal(bodyBetas)
		fields = append(fields, field{"anthropic_beta", v})
	}
	v, _ := json.Marshal(version)
	fields = append(fields, field{"anthropic_version", v})
	var out bytes.Buffer
	out.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			out.WriteByte(',')
		}
		kb, _ := json.Marshal(f.key)
		out.Write(kb)
		out.WriteByte(':')
		out.Write(f.val)
	}
	out.WriteByte('}')
	return out.Bytes(), bodyBetas, nil
}

// cloudOnlyBeta reports a beta no cloud offers, which the clouds refuse
// with a 400: server-side refusal fallback (server-side-fallback-*) is on
// the Claude API and Claude on Google Cloud as Anthropic runs it, not on
// Vertex or Bedrock. cloudBody leaves it out, and the body's fallbacks
// with it, so a caller that asks for fallback everywhere (the platform's
// assistant) still reaches a cloud: a refusal there stays a refusal.
func cloudOnlyBeta(b string) bool {
	return strings.HasPrefix(b, "server-side-fallback-")
}

// cacheOnLastBlock puts a cache_control object on the last content block
// of the last message, unless that block has one; a string content becomes
// one text block first. ok is false when there is no block to put it on.
func cacheOnLastBlock(messages, cacheControl json.RawMessage) (json.RawMessage, bool) {
	var msgs []json.RawMessage
	if json.Unmarshal(messages, &msgs) != nil || len(msgs) == 0 {
		return nil, false
	}
	var last map[string]json.RawMessage
	if json.Unmarshal(msgs[len(msgs)-1], &last) != nil || last == nil {
		return nil, false
	}
	var blocks []map[string]json.RawMessage
	var text string
	switch content := bytes.TrimSpace(last["content"]); {
	case json.Unmarshal(content, &text) == nil && len(content) > 0 && content[0] == '"':
		blocks = []map[string]json.RawMessage{{"type": json.RawMessage(`"text"`), "text": content}}
	case json.Unmarshal(content, &blocks) == nil && len(blocks) > 0 && blocks[len(blocks)-1] != nil:
		if _, has := blocks[len(blocks)-1]["cache_control"]; has {
			return messages, true
		}
	default:
		return nil, false
	}
	blocks[len(blocks)-1]["cache_control"] = cacheControl
	var err error
	if last["content"], err = marshalRaw(blocks); err != nil {
		return nil, false
	}
	if msgs[len(msgs)-1], err = marshalRaw(last); err != nil {
		return nil, false
	}
	out, err := marshalRaw(msgs)
	return out, err == nil
}

// marshalRaw encodes v without escaping HTML, so that the values it holds
// keep their text.
func marshalRaw(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// anthropicErrorOf is the error answer of a cloud in Anthropic's shape,
// for the messages routes, whose clients read it: an Anthropic error as
// it came (Vertex passes Anthropic's through), else the cloud's message
// under the error type its status stands for.
func anthropicErrorOf(status int, raw []byte) []byte {
	var a struct {
		Type  string `json:"type"`
		Error *struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &a) == nil && a.Type == "error" && a.Error != nil && a.Error.Type != "" {
		return raw
	}
	var m struct {
		Message string `json:"message"`
	}
	var g struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	msg := ""
	if json.Unmarshal(raw, &m) == nil && m.Message != "" {
		msg = m.Message
	} else if json.Unmarshal(raw, &g) == nil && g.Error.Message != "" {
		msg = g.Error.Message
	}
	if msg == "" {
		msg = "the upstream answered " + strconv.Itoa(status)
	}
	typ := "api_error"
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		typ = "invalid_request_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		typ = "request_too_large"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case http.StatusServiceUnavailable, 529:
		typ = "overloaded_error"
	}
	out, _ := json.Marshal(AnthropicErrorBody{Type: "error", Error: ErrorDetail{Type: typ, Message: msg}})
	return out
}

// ---- Whole calls: embeddings and rerank ------------------------------------

// cloudCall posts a JSON body to a cloud and decodes a 200 answer into
// out. It returns the answer's headers, which carry Bedrock's token counts.
// Failures are noted on the upstream; nothing from the body, the URL or
// the credential goes into the error.
func (s *Server) cloudCall(ctx context.Context, up *upstream, target string, body any, out any) (http.Header, *callError) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, &callError{status: http.StatusInternalServerError, kind: "encode"}
	}
	hdr := http.Header{}
	hdr.Set("Accept", "application/json")
	resp, st, e := s.send(ctx, up, &outbound{url: target, body: payload, hdr: hdr})
	if e != nil {
		return nil, e
	}
	defer st.end()
	defer resp.Body.Close()
	fail := func(kind string, status int) *callError {
		if kind != OutcomeCanceled {
			up.noteResult(kind)
		}
		return &callError{status: status, kind: kind}
	}
	if resp.StatusCode != http.StatusOK {
		// The body is not read into anything: a cloud may quote the
		// request in it.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fail(OutcomeUpstreamAuth, http.StatusBadGateway)
		}
		return nil, fail(fmt.Sprintf("%s%d", outcomeStatusPrefix, resp.StatusCode), http.StatusBadGateway)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		e := st.transportError(err)
		return nil, fail(e.kind, e.status)
	}
	if len(raw) > maxAnswerBytes || json.Unmarshal(raw, out) != nil {
		return nil, fail(OutcomeMalformed, http.StatusBadGateway)
	}
	return resp.Header, nil
}

// inParallel runs n requests of one call, at most workers at a time, and
// returns the first failure; the requests still running are canceled.
func inParallel(ctx context.Context, n, workers int, do func(ctx context.Context, i int) *callError) *callError {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu    sync.Mutex
		first *callError
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, max(workers, 1))
	for i := 0; i < n; i++ {
		mu.Lock()
		stop := first != nil
		mu.Unlock()
		if stop {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			if e := do(ctx, i); e != nil {
				mu.Lock()
				if first == nil {
					first = e
					cancel()
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return first
}

// batches cuts n items into runs of at most size: their start and end.
func batches(n, size int) [][2]int {
	var out [][2]int
	for i := 0; i < n; i += size {
		out = append(out, [2]int{i, min(i+size, n)})
	}
	return out
}

// bedrockEmbedFamily is the request shape a Bedrock embedding model
// takes: "cohere", "titan", or "" for a model the gateway cannot call.
// A cross-region inference profile (us.cohere.embed-v4:0) counts as its
// model.
func bedrockEmbedFamily(model string) string {
	switch {
	case strings.Contains(model, "cohere.embed-"):
		return "cohere"
	case strings.Contains(model, "amazon.titan-embed-text-"):
		return "titan"
	}
	return ""
}

// cloudEmbed embeds inputs on a cloud: vectors in input order and the
// tokens counted, 0 when the cloud counts none.
func (s *Server) cloudEmbed(ctx context.Context, up *upstream, a Alias, inputs []string, dims int, inputType string) ([]Embedding, int64, *callError) {
	vectors := make([]json.RawMessage, len(inputs))
	var (
		mu     sync.Mutex
		tokens int64
	)
	count := func(n int64) {
		mu.Lock()
		tokens += n
		mu.Unlock()
	}
	malformed := func() *callError {
		up.noteResult(OutcomeMalformed)
		return &callError{status: http.StatusBadGateway, kind: OutcomeMalformed}
	}
	var e *callError
	switch {
	case up.cfg.Kind == KindBedrock && bedrockEmbedFamily(a.Model) == "titan":
		// Titan text embeddings take one text per request; v1 knows
		// neither dimensions nor normalize.
		v2 := !strings.Contains(a.Model, "titan-embed-text-v1")
		e = inParallel(ctx, len(inputs), titanWorkers, func(ctx context.Context, i int) *callError {
			body := map[string]any{"inputText": inputs[i]}
			if v2 {
				body["normalize"] = true
				if dims > 0 {
					body["dimensions"] = dims
				}
			}
			var ans struct {
				Embedding           json.RawMessage `json:"embedding"`
				InputTextTokenCount int64           `json:"inputTextTokenCount"`
			}
			hdr, e := s.cloudCall(ctx, up, bedrockModelURL(up, a.Model, false), body, &ans)
			if e != nil {
				return e
			}
			if !isArray(ans.Embedding) {
				return malformed()
			}
			vectors[i] = ans.Embedding
			if n := headerCount(hdr); n > 0 {
				count(n)
			} else {
				count(ans.InputTextTokenCount)
			}
			return nil
		})
	case up.cfg.Kind == KindBedrock:
		// Cohere Embed: up to 96 texts per request. v3 takes no
		// output_dimension.
		cohereType := "search_document"
		if inputType == InputTypeQuery {
			cohereType = "search_query"
		}
		runs := batches(len(inputs), cohereBatch)
		e = inParallel(ctx, len(runs), cloudWorkers, func(ctx context.Context, b int) *callError {
			lo, hi := runs[b][0], runs[b][1]
			body := map[string]any{"texts": inputs[lo:hi], "input_type": cohereType, "embedding_types": []string{"float"}}
			if dims > 0 && !strings.Contains(a.Model, "-v3") {
				body["output_dimension"] = dims
			}
			var ans struct {
				Embeddings json.RawMessage `json:"embeddings"`
			}
			hdr, e := s.cloudCall(ctx, up, bedrockModelURL(up, a.Model, false), body, &ans)
			if e != nil {
				return e
			}
			// embeddings_by_type: {"float": [[...]]}; embeddings_floats:
			// [[...]].
			var byType struct {
				Float []json.RawMessage `json:"float"`
			}
			var floats []json.RawMessage
			if json.Unmarshal(ans.Embeddings, &byType) == nil && byType.Float != nil {
				floats = byType.Float
			} else if json.Unmarshal(ans.Embeddings, &floats) != nil {
				return malformed()
			}
			if len(floats) != hi-lo {
				return malformed()
			}
			for k, v := range floats {
				if !isArray(v) {
					return malformed()
				}
				vectors[lo+k] = v
			}
			count(headerCount(hdr))
			return nil
		})
	default:
		size := vertexBatch
		if strings.HasPrefix(a.Model, "gemini-embedding") {
			size = geminiBatch
		}
		task := ""
		switch inputType {
		case InputTypeQuery:
			task = "RETRIEVAL_QUERY"
		case InputTypeDocument:
			task = "RETRIEVAL_DOCUMENT"
		}
		runs := batches(len(inputs), size)
		e = inParallel(ctx, len(runs), cloudWorkers, func(ctx context.Context, b int) *callError {
			lo, hi := runs[b][0], runs[b][1]
			instances := make([]map[string]any, 0, hi-lo)
			for _, t := range inputs[lo:hi] {
				in := map[string]any{"content": t}
				if task != "" {
					in["task_type"] = task
				}
				instances = append(instances, in)
			}
			body := map[string]any{"instances": instances}
			if dims > 0 {
				body["parameters"] = map[string]any{"outputDimensionality": dims}
			}
			var ans struct {
				Predictions []struct {
					Embeddings struct {
						Values     json.RawMessage `json:"values"`
						Statistics struct {
							TokenCount float64 `json:"token_count"`
						} `json:"statistics"`
					} `json:"embeddings"`
				} `json:"predictions"`
			}
			if _, e := s.cloudCall(ctx, up, vertexModelURL(up, "google", a.Model, ":predict"), body, &ans); e != nil {
				return e
			}
			if len(ans.Predictions) != hi-lo {
				return malformed()
			}
			var n int64
			for k, p := range ans.Predictions {
				if !isArray(p.Embeddings.Values) {
					return malformed()
				}
				vectors[lo+k] = p.Embeddings.Values
				if c := p.Embeddings.Statistics.TokenCount; c > 0 && !math.IsInf(c, 0) {
					n += int64(c)
				}
			}
			count(n)
			return nil
		})
	}
	if e != nil {
		return nil, 0, e
	}
	out := make([]Embedding, len(inputs))
	for i, v := range vectors {
		out[i] = Embedding{Object: "embedding", Index: i, Embedding: bytes.TrimSpace(v)}
	}
	return out, tokens, nil
}

// headerCount is Bedrock's X-Amzn-Bedrock-Input-Token-Count, 0 when
// absent.
func headerCount(h http.Header) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-Amzn-Bedrock-Input-Token-Count")), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func isArray(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) >= 2 && raw[0] == '['
}

// cloudRerank scores documents on a cloud: Bedrock's Rerank API, or the
// Discovery Engine ranking API in runs of 200 records, whose scores are
// absolute and so merge across runs. Results come best first, at most
// topN.
func (s *Server) cloudRerank(ctx context.Context, up *upstream, a Alias, query string, docs []string, topN int) ([]RerankResult, *callError) {
	malformed := func() *callError {
		up.noteResult(OutcomeMalformed)
		return &callError{status: http.StatusBadGateway, kind: OutcomeMalformed}
	}
	var results []RerankResult
	switch up.cfg.Kind {
	case KindBedrock:
		arn := a.Model
		if !strings.HasPrefix(arn, "arn:") {
			arn = "arn:aws:bedrock:" + up.cfg.Region + "::foundation-model/" + a.Model
		}
		sources := make([]map[string]any, len(docs))
		for i, d := range docs {
			sources[i] = map[string]any{
				"type":                 "INLINE",
				"inlineDocumentSource": map[string]any{"type": "TEXT", "textDocument": map[string]any{"text": d}},
			}
		}
		body := map[string]any{
			"queries": []map[string]any{{"type": "TEXT", "textQuery": map[string]any{"text": query}}},
			"sources": sources,
			"rerankingConfiguration": map[string]any{
				"type": "BEDROCK_RERANKING_MODEL",
				"bedrockRerankingConfiguration": map[string]any{
					"modelConfiguration": map[string]any{"modelArn": arn},
					"numberOfResults":    topN,
				},
			},
		}
		var ans struct {
			Results *[]struct {
				Index          *int     `json:"index"`
				RelevanceScore *float64 `json:"relevanceScore"`
			} `json:"results"`
		}
		if _, e := s.cloudCall(ctx, up, up.rankBase+"/rerank", body, &ans); e != nil {
			return nil, e
		}
		if ans.Results == nil {
			return nil, malformed()
		}
		for _, r := range *ans.Results {
			if r.Index == nil || r.RelevanceScore == nil {
				return nil, malformed()
			}
			results = append(results, RerankResult{Index: *r.Index, RelevanceScore: *r.RelevanceScore})
		}
	default:
		target := up.rankBase + "/v1/projects/" + url.PathEscape(up.cfg.Project) +
			"/locations/global/rankingConfigs/default_ranking_config:rank"
		runs := batches(len(docs), rankBatch)
		parts := make([][]RerankResult, len(runs))
		e := inParallel(ctx, len(runs), cloudWorkers, func(ctx context.Context, b int) *callError {
			lo, hi := runs[b][0], runs[b][1]
			records := make([]map[string]any, 0, hi-lo)
			for i := lo; i < hi; i++ {
				records = append(records, map[string]any{"id": strconv.Itoa(i), "content": docs[i]})
			}
			body := map[string]any{"model": a.Model, "query": query, "records": records, "topN": hi - lo}
			var ans struct {
				Records *[]struct {
					ID    string  `json:"id"`
					Score float64 `json:"score"`
				} `json:"records"`
			}
			if _, e := s.cloudCall(ctx, up, target, body, &ans); e != nil {
				return e
			}
			if ans.Records == nil {
				return malformed()
			}
			for _, r := range *ans.Records {
				i, err := strconv.Atoi(r.ID)
				if err != nil || i < lo || i >= hi {
					return malformed()
				}
				// proto3 JSON leaves a zero score out.
				parts[b] = append(parts[b], RerankResult{Index: i, RelevanceScore: r.Score})
			}
			return nil
		})
		if e != nil {
			return nil, e
		}
		for _, p := range parts {
			results = append(results, p...)
		}
	}
	seen := make(map[int]bool, len(results))
	for _, r := range results {
		if r.Index < 0 || r.Index >= len(docs) || seen[r.Index] || math.IsNaN(r.RelevanceScore) || math.IsInf(r.RelevanceScore, 0) {
			return nil, malformed()
		}
		seen[r.Index] = true
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].RelevanceScore > results[j].RelevanceScore })
	if len(results) > topN {
		results = results[:topN]
	}
	if results == nil {
		results = []RerankResult{}
	}
	return results, nil
}
