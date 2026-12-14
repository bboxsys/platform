package gateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Credentials of the stand-in clouds. None is real; the tests look for
// each in every answer, log line and usage record.
const (
	bedrockAPIKey   = "ABSK-example-bedrock-key"
	awsAccessKeyID  = "AKIDTESTGATEWAY0005"
	awsSecretKey    = "test-secret-access-key-0006"
	awsSessionToken = "test-session-token-0007"
	gcpClientID     = "test-client-id-0010.apps.example.com"
	gcpClientSecret = "test-client-secret-0008"
	gcpRefreshToken = "test-refresh-token-0009"
	gcpEmail        = "gateway@test-project-1.iam.example.com"
	gcpProject      = "test-project-1"
	accessTokenStem = "ya29.test-access-token-"
)

// cloudTime is the clock SigV4 signs with in these tests.
var cloudTime = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// ---- A stand-in cloud ----------------------------------------------------------

// cloudReq is one request the stand-in received.
type cloudReq struct {
	method  string
	path    string // escaped, as sent
	host    string
	header  http.Header
	body    []byte
	payload map[string]any
}

// cloudStub stands in for Bedrock, Vertex, Discovery Engine and Google's
// token endpoint on one server. Each route checks the request's sign-in as
// the cloud would (auth) before it answers.
type cloudStub struct {
	*httptest.Server
	t *testing.T

	mu     sync.Mutex
	calls  []cloudReq
	routes map[string]func(w http.ResponseWriter, c cloudReq)
	// auth is how Bedrock's routes expect to be signed in to: "key" (an
	// API key) or "sigv4". Vertex's routes (/v1/projects/...) always
	// expect a token the token endpoint minted.
	auth string

	// The token endpoint.
	saKey     *rsa.PrivateKey
	expiresIn int
	mints     int
	issued    map[string]bool
	refuse    bool
}

func newCloudStub(t *testing.T) *cloudStub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	c := &cloudStub{t: t, routes: map[string]func(http.ResponseWriter, cloudReq){}, saKey: key, expiresIn: 3600, issued: map[string]bool{}}
	c.Server = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.Close)
	return c
}

func (c *cloudStub) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := cloudReq{method: r.Method, path: r.URL.EscapedPath(), host: r.Host, header: r.Header.Clone(), body: raw}
	_ = json.Unmarshal(raw, &req.payload)
	if r.URL.Path == "/token" {
		c.token(w, req)
		return
	}
	c.mu.Lock()
	c.calls = append(c.calls, req)
	route := c.routes[req.path]
	auth := c.auth
	c.mu.Unlock()
	if route == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err := c.check(auth, req); err != nil {
		c.t.Errorf("sign-in refused on %s: %v", req.path, err)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	route(w, req)
}

func (c *cloudStub) on(path string, h func(w http.ResponseWriter, req cloudReq)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.routes[path] = h
}

func (c *cloudStub) setAuth(a string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.auth = a
}

func (c *cloudStub) call(i int) cloudReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[i]
}

func (c *cloudStub) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *cloudStub) minted() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mints
}

// check verifies a request's sign-in.
func (c *cloudStub) check(auth string, req cloudReq) error {
	if strings.HasPrefix(req.path, "/v1/projects/") {
		auth = "vertex"
	}
	switch auth {
	case "key":
		if req.header.Get("Authorization") != "Bearer "+bedrockAPIKey {
			return errors.New("not the API key")
		}
	case "sigv4":
		return verifySigV4(req, awsAccessKeyID, awsSecretKey, "us-west-2", "bedrock", cloudTime)
	case "vertex":
		tok, ok := strings.CutPrefix(req.header.Get("Authorization"), "Bearer ")
		c.mu.Lock()
		known := c.issued[tok]
		c.mu.Unlock()
		if !ok || !known {
			return errors.New("not a token the endpoint minted")
		}
	default:
		return errors.New("no sign-in expected")
	}
	return nil
}

// token is Google's OAuth token endpoint: the JWT bearer grant of a
// service account (its assertion checked against the key's public half)
// and the refresh token grant of an authorized user.
func (c *cloudStub) token(w http.ResponseWriter, req cloudReq) {
	form, _ := url.ParseQuery(string(req.body))
	c.mu.Lock()
	refuse := c.refuse
	c.mu.Unlock()
	ok := false
	switch form.Get("grant_type") {
	case "urn:ietf:params:oauth:grant-type:jwt-bearer":
		claims, err := verifyJWT(form.Get("assertion"), &c.saKey.PublicKey)
		ok = err == nil && claims["iss"] == gcpEmail && claims["scope"] == cloudPlatformScope && claims["aud"] == c.URL+"/token"
	case "refresh_token":
		ok = form.Get("refresh_token") == gcpRefreshToken && form.Get("client_id") == gcpClientID && form.Get("client_secret") == gcpClientSecret
	}
	if !ok || refuse {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"`+upstreamEcho+`"}`)
		return
	}
	var ans map[string]any
	require.NoError(c.t, json.Unmarshal(readTestdata(c.t, "vertex/token.response.json"), &ans))
	c.mu.Lock()
	c.mints++
	tok := accessTokenStem + strconv.Itoa(c.mints)
	c.issued[tok] = true
	ans["access_token"], ans["expires_in"] = tok, c.expiresIn
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ans)
}

// verifyJWT checks an RS256 JWT and returns its claims.
func verifyJWT(token string, pub *rsa.PublicKey) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	return claims, json.Unmarshal(raw, &claims)
}

// serviceAccountJSON is a service account key file whose token_uri is
// the stand-in's token endpoint.
func (c *cloudStub) serviceAccountJSON(t *testing.T) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(c.saKey)
	require.NoError(t, err)
	return mustJSON(map[string]any{
		"type": "service_account", "project_id": gcpProject, "private_key_id": "0123456789abcdef",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": gcpEmail, "client_id": "1234567890", "token_uri": c.URL + "/token",
	})
}

// authorizedUserJSON is what gcloud auth application-default login
// writes, with token_uri set to the stand-in.
func (c *cloudStub) authorizedUserJSON() string {
	return mustJSON(map[string]any{
		"type": "authorized_user", "client_id": gcpClientID, "client_secret": gcpClientSecret,
		"refresh_token": gcpRefreshToken, "token_uri": c.URL + "/token",
	})
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return raw
}

// answer writes a testdata file as a JSON answer.
func answer(t *testing.T, name string, hdr map[string]string) func(w http.ResponseWriter, req cloudReq) {
	return func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", "application/json")
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		_, _ = w.Write(readTestdata(t, name))
	}
}

// ---- SigV4, checked by hand ---------------------------------------------------

// sigV4Signature computes a SigV4 signature as AWS's documentation
// describes it, independently of the SDK: the canonical request (the
// escaped path escaped once more, as every service but S3 does), the
// string to sign and the derived key.
func sigV4Signature(method, escapedPath, host string, hdr http.Header, signed []string, body []byte, secret, region, service string, at time.Time) string {
	var uri strings.Builder
	for i := 0; i < len(escapedPath); i++ {
		ch := escapedPath[i]
		if ch == '/' || 'A' <= ch && ch <= 'Z' || 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			uri.WriteByte(ch)
		} else {
			fmt.Fprintf(&uri, "%%%02X", ch)
		}
	}
	var canonHeaders strings.Builder
	for _, h := range signed {
		var v string
		switch h {
		case "host":
			v = host
		case "content-length":
			v = strconv.Itoa(len(body))
		default:
			v = strings.Join(hdr.Values(h), ",")
		}
		canonHeaders.WriteString(h + ":" + strings.Join(strings.Fields(v), " ") + "\n")
	}
	payload := sha256.Sum256(body)
	creq := method + "\n" + uri.String() + "\n\n" + canonHeaders.String() + "\n" + strings.Join(signed, ";") + "\n" + hex.EncodeToString(payload[:])
	date := at.UTC().Format("20060102")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	creqSum := sha256.Sum256([]byte(creq))
	sts := "AWS4-HMAC-SHA256\n" + at.UTC().Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(creqSum[:])
	mac := func(key []byte, data string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(data))
		return h.Sum(nil)
	}
	k := mac([]byte("AWS4"+secret), date)
	k = mac(k, region)
	k = mac(k, service)
	k = mac(k, "aws4_request")
	return hex.EncodeToString(mac(k, sts))
}

// verifySigV4 checks a received request's Authorization header as AWS
// would: the credential scope, the date and the signature.
func verifySigV4(req cloudReq, akid, secret, region, service string, at time.Time) error {
	auth, ok := strings.CutPrefix(req.header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
	if !ok {
		return errors.New("not SigV4")
	}
	fields := map[string]string{}
	for _, part := range strings.Split(auth, ", ") {
		k, v, _ := strings.Cut(part, "=")
		fields[k] = v
	}
	if want := akid + "/" + at.Format("20060102") + "/" + region + "/" + service + "/aws4_request"; fields["Credential"] != want {
		return errors.New("credential scope")
	}
	if req.header.Get("X-Amz-Date") != at.Format("20060102T150405Z") {
		return errors.New("date")
	}
	signed := strings.Split(fields["SignedHeaders"], ";")
	if !sort.StringsAreSorted(signed) {
		return errors.New("signed headers not sorted")
	}
	if got := sigV4Signature(req.method, req.path, req.host, req.header, signed, req.body, secret, region, service, at); got != fields["Signature"] {
		return errors.New("signature")
	}
	return nil
}

// AWS's SigV4 test data (DynamoDB CreateTable with a session token, as
// Google's AWS signer tests carry it): the hand-written signature above
// and the SDK's signer both reach the published answer.
func TestSigV4KnownAnswer(t *testing.T) {
	const want = "ae7b75b3c0a9ef64626a4e9e6c3d503745dd0a109cb35d56d87c617eae804c00"
	body := `{"KeySchema":[{"KeyType":"HASH","AttributeName":"Id"}],"TableName":"TestTable","AttributeDefinitions":[{"AttributeName":"Id","AttributeType":"S"}],"ProvisionedThroughput":{"WriteCapacityUnits":5,"ReadCapacityUnits":5}}`
	at := time.Date(2020, 8, 11, 6, 55, 22, 0, time.UTC)
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/x-amz-json-1.0")
	hdr.Set("X-Amz-Target", "DynamoDB_20120810.CreateTable")
	hdr.Set("X-Amz-Date", "20200811T065522Z")
	hdr.Set("X-Amz-Security-Token", "sessionTok")
	got := sigV4Signature(http.MethodPost, "/", "dynamodb.us-east-2.amazonaws.com", hdr,
		[]string{"content-type", "host", "x-amz-date", "x-amz-security-token", "x-amz-target"}, []byte(body), "secret", "us-east-2", "dynamodb", at)
	assert.Equal(t, want, got)

	req, err := http.NewRequest(http.MethodPost, "https://dynamodb.us-east-2.amazonaws.com/", strings.NewReader(body))
	require.NoError(t, err)
	req.ContentLength = 0 // the published answer signs no content-length
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "DynamoDB_20120810.CreateTable")
	sum := sha256.Sum256([]byte(body))
	require.NoError(t, v4.NewSigner().SignHTTP(context.Background(), aws.Credentials{AccessKeyID: "accessKeyID", SecretAccessKey: "secret", SessionToken: "sessionTok"},
		req, hex.EncodeToString(sum[:]), "dynamodb", "us-east-2", at))
	assert.Equal(t, "AWS4-HMAC-SHA256 Credential=accessKeyID/20200811/us-east-2/dynamodb/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-amz-security-token;x-amz-target, Signature="+want,
		req.Header.Get("Authorization"))
}

// ---- The gateway in front of both clouds ----------------------------------------

func cloudFixture(t *testing.T, stub *cloudStub, mutate ...func(*Options)) *fixture {
	t.Helper()
	all := append([]func(*Options){func(o *Options) {
		o.Config.Upstreams["bedrock"] = Upstream{Kind: KindBedrock, Region: "us-west-2", BaseURL: stub.URL, Credential: "bedrock", Timeout: 2 * time.Second}
		o.Config.Upstreams["vertex"] = Upstream{Kind: KindVertex, Project: gcpProject, Location: "us-central1", BaseURL: stub.URL, Credential: "vertex", Timeout: 2 * time.Second}
		claude := Prices{Input: "4", Output: "20", CacheRead: "0.20"}
		for name, a := range map[string]Alias{
			"cohere-embed":   {Type: TypeEmbedding, Upstream: "bedrock", Model: "cohere.embed-v4:0", Dimensions: 4, InputType: InputTypeDocument, Prices: Prices{Input: "100", Output: "0", Request: "0.001"}},
			"titan-embed":    {Type: TypeEmbedding, Upstream: "bedrock", Model: "amazon.titan-embed-text-v2:0", Dimensions: 4, Prices: Prices{Input: "100", Output: "0"}},
			"bedrock-rerank": {Type: TypeRerank, Upstream: "bedrock", Model: "cohere.rerank-v3-5:0", Prices: Prices{Request: "0.002"}},
			"claude-bedrock": {Type: TypeMessages, Upstream: "bedrock", Model: "anthropic.claude-opus-5-5-v1:0", Prices: claude},
			"gpt-bedrock":    {Type: TypeChat, Upstream: "bedrock", Model: "openai.gpt-oss-120b-1:0", Prices: Prices{Input: "1", Output: "2"}},
			"gecko-embed":    {Type: TypeEmbedding, Upstream: "vertex", Model: "text-embedding-005", Dimensions: 4, InputType: InputTypeDocument, Prices: Prices{Input: "100", Output: "0"}},
			"vertex-rerank":  {Type: TypeRerank, Upstream: "vertex", Model: "semantic-ranker-default@latest", Prices: Prices{Request: "0.001"}},
			"claude-vertex":  {Type: TypeMessages, Upstream: "vertex", Model: "claude-opus-5-5@20261101", Prices: claude},
			"gemini-chat":    {Type: TypeChat, Upstream: "vertex", Model: "gemini-2.5-flash"},
		} {
			o.Config.Aliases[name] = a
		}
	}}, mutate...)
	f := newFixture(t, all...)
	f.gw.now = func() time.Time { return cloudTime }
	return f
}

// cloudNoLeak fails when a credential, a token, a text or an upstream
// answer appears in the logs, the usage records or the given bodies.
func cloudNoLeak(t *testing.T, f *fixture, bodies ...string) {
	t.Helper()
	f.usage.mu.Lock()
	recs := mustJSON(f.usage.records)
	f.usage.mu.Unlock()
	everything := strings.Join(append([]string{f.logs.all(), recs}, bodies...), "\n")
	for _, s := range []string{bedrockAPIKey, awsAccessKeyID, awsSecretKey, awsSessionToken, gcpClientSecret, gcpRefreshToken,
		accessTokenStem, "PRIVATE KEY", secretText, secretQuery, upstreamEcho, "invalid_grant"} {
		assert.NotContains(t, everything, s)
	}
}

// messagesFor is the test's messages body naming an alias.
func messagesFor(alias string, stream bool) string {
	b := strings.Replace(messagesBody, `"model":"claude-opus-5-5"`, `"model":"`+alias+`"`, 1)
	if stream {
		b = strings.Replace(b, `"stream":false`, `"stream":true`, 1)
	}
	return b
}

func assertJSONFile(t *testing.T, name string, got []byte) {
	t.Helper()
	assert.JSONEq(t, string(readTestdata(t, name)), string(got), name)
}

// ---- Bedrock ---------------------------------------------------------------------

func TestBedrockEmbeddingsCohereWithAnAPIKey(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/model/cohere.embed-v4%3A0/invoke", answer(t, "bedrock/cohere-embed.response.json", map[string]string{"X-Amzn-Bedrock-Input-Token-Count": "12"}))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)

	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "cohere-embed", "input": []string{secretText, "two"}}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans EmbeddingResponse
	r.decode(t, &ans)
	assert.Equal(t, "cohere.embed-v4:0", ans.Model, "the model id, never the alias")
	require.Len(t, ans.Data, 2)
	assert.JSONEq(t, `[0.5,0.5,0.5,0.5]`, string(ans.Data[0].Embedding))
	assert.JSONEq(t, `[0.1,0.2,0.3,0.4]`, string(ans.Data[1].Embedding))
	assert.EqualValues(t, 12, ans.Usage.PromptTokens)

	got := stub.call(0)
	assertJSONFile(t, "bedrock/cohere-embed.request.json", got.body)
	assert.Equal(t, "application/json", got.header.Get("Content-Type"))
	assert.Empty(t, got.header.Get("X-Amz-Date"), "an API key is a bearer, not a signature")

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationEmbeddings, rec.Operation)
	assert.Equal(t, "bedrock", rec.Provider)
	assert.Equal(t, "cohere.embed-v4:0", rec.Model)
	assert.EqualValues(t, 12, rec.Usage.InputTokens)
	// 12 tokens at $100 a million, plus $0.001 a call.
	assert.EqualValues(t, 1200+1000, rec.Usage.CostMicros)
	cloudNoLeak(t, f, r.body)
}

func TestBedrockEmbeddingsTitanSignedWithSigV4(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("sigv4")
	var want []map[string]any
	require.NoError(t, json.Unmarshal(readTestdata(t, "bedrock/titan-embed.requests.json"), &want))
	stub.on("/model/amazon.titan-embed-text-v2%3A0/invoke", func(w http.ResponseWriter, req cloudReq) {
		var ans map[string]any
		require.NoError(t, json.Unmarshal(readTestdata(t, "bedrock/titan-embed.response.json"), &ans))
		for i, body := range want {
			if body["inputText"] == req.payload["inputText"] {
				assert.JSONEq(t, mustJSON(body), string(req.body))
				ans["embedding"] = []float64{float64(i + 1), 0, 0, 0}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ans)
	})
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", mustJSON(map[string]string{"access_key_id": awsAccessKeyID, "secret_access_key": awsSecretKey, "session_token": awsSessionToken}))

	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "titan-embed", "input": []string{secretText, "two"}}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans EmbeddingResponse
	r.decode(t, &ans)
	require.Len(t, ans.Data, 2)
	assert.JSONEq(t, `[1,0,0,0]`, string(ans.Data[0].Embedding), "one call per text, in input order")
	assert.JSONEq(t, `[2,0,0,0]`, string(ans.Data[1].Embedding))
	assert.EqualValues(t, 6, ans.Usage.PromptTokens, "Titan's inputTextTokenCount, summed")
	require.Equal(t, 2, stub.count())

	// The signature is deterministic for a fixed clock: the header is
	// exactly what AWS's algorithm gives for the request.
	got := stub.call(0)
	require.NoError(t, verifySigV4(got, awsAccessKeyID, awsSecretKey, "us-west-2", "bedrock", cloudTime))
	auth := got.header.Get("Authorization")
	assert.True(t, strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+awsAccessKeyID+"/20261207/us-west-2/bedrock/aws4_request, SignedHeaders="), auth)
	assert.Contains(t, auth, "x-amz-security-token")
	assert.Equal(t, awsSessionToken, got.header.Get("X-Amz-Security-Token"))
	assert.Equal(t, "20261207T120000Z", got.header.Get("X-Amz-Date"))
	signed := strings.Split(strings.Split(strings.Split(auth, "SignedHeaders=")[1], ",")[0], ";")
	sig := sigV4Signature(got.method, got.path, got.host, got.header, signed, got.body, awsSecretKey, "us-west-2", "bedrock", cloudTime)
	assert.True(t, strings.HasSuffix(auth, "Signature="+sig))

	f.waitUsage(t, 1)
	assert.EqualValues(t, 600, f.usage.last(t).Usage.CostMicros, "6 tokens at $100 a million")
	cloudNoLeak(t, f, r.body)
}

func TestBedrockRerank(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/rerank", answer(t, "bedrock/rerank.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", mustJSON(map[string]string{"api_key": bedrockAPIKey}))

	r := f.do(t, f.admin, http.MethodPost, "/v1/rerank", map[string]any{"model": "bedrock-rerank", "query": secretQuery, "documents": []string{secretText, "two", "three"}, "top_n": 2}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans RerankResponse
	r.decode(t, &ans)
	assert.Equal(t, "cohere.rerank-v3-5:0", ans.Model)
	assert.Equal(t, []RerankResult{{Index: 2, RelevanceScore: 0.91}, {Index: 0, RelevanceScore: 0.42}}, ans.Results)
	assertJSONFile(t, "bedrock/rerank.request.json", stub.call(0).body)

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationRerank, rec.Operation)
	assert.EqualValues(t, 2000, rec.Usage.CostMicros, "a rerank is priced per call")
	cloudNoLeak(t, f, r.body)
}

func TestBedrockMessages(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("sigv4")
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke", answer(t, "bedrock/messages.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", mustJSON(map[string]string{"access_key_id": awsAccessKeyID, "secret_access_key": awsSecretKey}))

	resp, body := f.post(t, f.admin, "/v1/messages?beta=true", messagesFor("claude-bedrock", false), map[string]string{
		"anthropic-version": "2023-06-01", "anthropic-beta": "some-beta", "x-claude-code-session-id": "sess-b",
	})
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	want := strings.Replace(string(readTestdata(t, "bedrock/messages.response.json")),
		`"cache_read_input_tokens": 10000`, `"cache_read_input_tokens": 10000,"cost_micros":16000`, 1)
	assert.Equal(t, want, body, "the answer as Bedrock gave it, with the gateway's cost in its usage")

	got := stub.call(0)
	assertJSONFile(t, "bedrock/messages.request.json", got.body)
	assert.Empty(t, got.header.Get("Anthropic-Beta"), "no request header is passed to a cloud")
	assert.Empty(t, got.header.Get("Anthropic-Version"))
	assert.Empty(t, got.header.Get("X-Api-Key"))
	assert.Empty(t, got.header.Get("X-Amz-Security-Token"), "no session token, none sent")
	assert.Equal(t, "application/json", got.header.Get("Accept"))

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, ai.OperationMessages, rec.Operation)
	assert.Equal(t, "claude-bedrock", rec.Alias)
	assert.Equal(t, "sess-b", rec.SessionID)
	assert.EqualValues(t, 1000, rec.Usage.InputTokens)
	assert.EqualValues(t, 500, rec.Usage.OutputTokens)
	assert.EqualValues(t, 10000, rec.Usage.CacheReadTokens)
	// 1000*4 + 500*20 + 10000*0.20 millionths of a dollar.
	assert.EqualValues(t, 16000, rec.Usage.CostMicros)
	cloudNoLeak(t, f)
}

// streamEvents are the Anthropic events of the recorded Bedrock stream.
func streamEvents(t *testing.T) [][]byte {
	t.Helper()
	var out [][]byte
	for _, line := range bytes.Split(bytes.TrimSpace(readTestdata(t, "bedrock/messages-stream.events.jsonl")), []byte("\n")) {
		out = append(out, line)
	}
	return out
}

// frame is one AWS event-stream message.
func frame(t *testing.T, headers map[string]string, payload []byte) []byte {
	t.Helper()
	var h eventstream.Headers
	for k, v := range headers {
		h.Set(k, eventstream.StringValue(v))
	}
	var buf bytes.Buffer
	require.NoError(t, eventstream.NewEncoder().Encode(&buf, eventstream.Message{Headers: h, Payload: payload}))
	return buf.Bytes()
}

// chunkFrame is a Bedrock chunk carrying one Anthropic event.
func chunkFrame(t *testing.T, event []byte) []byte {
	t.Helper()
	payload := mustJSON(map[string]string{"bytes": base64.StdEncoding.EncodeToString(event), "p": "abcdefghij"})
	return frame(t, map[string]string{":event-type": "chunk", ":content-type": "application/json", ":message-type": "event"}, []byte(payload))
}

func eventStreamAnswer(frames ...[]byte) func(w http.ResponseWriter, req cloudReq) {
	return func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", eventStreamType)
		fl := w.(http.Flusher)
		for _, fr := range frames {
			_, _ = w.Write(fr)
			fl.Flush()
		}
	}
}

func TestBedrockMessagesStreamFromEventStreamFrames(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	events := streamEvents(t)
	var frames [][]byte
	var want strings.Builder
	for _, e := range events {
		frames = append(frames, chunkFrame(t, e))
		var head struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal(e, &head))
		if head.Type == "message_delta" {
			// 100*4 + 50*20 millionths of a dollar.
			e = bytes.Replace(e, []byte(`"usage":{"output_tokens":50}`), []byte(`"usage":{"output_tokens":50,"cost_micros":1400}`), 1)
		}
		want.WriteString("event: " + head.Type + "\ndata: " + string(e) + "\n\n")
	}
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke-with-response-stream", eventStreamAnswer(frames...))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)

	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-bedrock", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))
	assert.Equal(t, want.String(), body, "every chunk relayed as an Anthropic server-sent event")
	got := stub.call(0)
	assert.Equal(t, "application/json", got.header.Get("X-Amzn-Bedrock-Accept"))
	var sent map[string]any
	require.NoError(t, json.Unmarshal(got.body, &sent))
	assert.NotContains(t, sent, "stream", "the URL says it streams")
	assert.NotContains(t, sent, "model")
	assert.Equal(t, bedrockAnthropicVersion, sent["anthropic_version"])

	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Empty(t, rec.Error)
	assert.EqualValues(t, 100, rec.Usage.InputTokens)
	assert.EqualValues(t, 50, rec.Usage.OutputTokens)
	assert.EqualValues(t, 100*4+50*20, rec.Usage.CostMicros)
	cloudNoLeak(t, f)
}

func TestBedrockStreamExceptionAndCorruptFrames(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	events := streamEvents(t)
	exception := frame(t, map[string]string{":message-type": "exception", ":exception-type": "throttlingException", ":content-type": "application/json"},
		[]byte(`{"message":"`+upstreamEcho+`"}`))
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke-with-response-stream", eventStreamAnswer(chunkFrame(t, events[0]), exception))
	f := cloudFixture(t, stub, func(o *Options) {
		o.Config.Aliases["claude-corrupt"] = Alias{Type: TypeMessages, Upstream: "bedrock", Model: "corrupt"}
	})
	f.vault.set("bedrock", bedrockAPIKey)

	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-bedrock", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Contains(t, body, "event: message_start\n")
	assert.Contains(t, body, "event: error\ndata: ")
	assert.Contains(t, body, `"type":"rate_limit_error"`)
	assert.NotContains(t, body, upstreamEcho, "the exception's message is not relayed")
	f.waitUsage(t, 1)
	assert.Equal(t, OutcomeStreamBroken, f.usage.last(t).Error)

	// A frame whose CRC does not match breaks the stream.
	bad := chunkFrame(t, events[1])
	bad[len(bad)-1] ^= 0xff
	stub.on("/model/corrupt/invoke-with-response-stream", eventStreamAnswer(chunkFrame(t, events[0]), bad, chunkFrame(t, events[5])))
	resp, body = f.post(t, f.admin, "/v1/messages", messagesFor("claude-corrupt", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Contains(t, body, "event: message_start\n")
	assert.NotContains(t, body, "message_stop")
	f.waitUsage(t, 2)
	assert.Equal(t, OutcomeStreamBroken, f.usage.last(t).Error)
	cloudNoLeak(t, f)
}

func TestBedrockChat(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/openai/v1/chat/completions", answer(t, "bedrock/chat.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)

	resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"gpt-bedrock","messages":[{"role":"user","content":"`+secretQuery+`"}],"max_tokens":32}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Contains(t, body, upstreamEcho)
	assertJSONFile(t, "bedrock/chat.request.json", stub.call(0).body)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.EqualValues(t, 20, rec.Usage.InputTokens)
	assert.EqualValues(t, 10, rec.Usage.OutputTokens)
	assert.EqualValues(t, 20*1+10*2, rec.Usage.CostMicros)
	cloudNoLeak(t, f)
}

// ---- Vertex ----------------------------------------------------------------------

const vertexBase = "/v1/projects/" + gcpProject + "/locations/us-central1"

func TestVertexEmbeddingsWithAServiceAccount(t *testing.T) {
	stub := newCloudStub(t)
	stub.on(vertexBase+"/publishers/google/models/text-embedding-005:predict", answer(t, "vertex/embed.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	for range 2 {
		r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "gecko-embed", "input": []string{secretText, "two"}}, false)
		require.Equal(t, http.StatusOK, r.status, r.body)
		var ans EmbeddingResponse
		r.decode(t, &ans)
		assert.Equal(t, "text-embedding-005", ans.Model)
		require.Len(t, ans.Data, 2)
		assert.JSONEq(t, `[0.1,0.2,0.3,0.4]`, string(ans.Data[1].Embedding))
		assert.EqualValues(t, 8, ans.Usage.PromptTokens, "statistics.token_count, summed")
		cloudNoLeak(t, f, r.body)
	}
	assert.Equal(t, 1, stub.minted(), "the token is cached while it is valid")
	got := stub.call(1)
	assertJSONFile(t, "vertex/embed.request.json", got.body)
	assert.Equal(t, "Bearer "+accessTokenStem+"1", got.header.Get("Authorization"))
	assert.Empty(t, got.header.Get("X-Goog-User-Project"), "a service account bills its own project")
	f.waitUsage(t, 2)
	assert.EqualValues(t, 800, f.usage.last(t).Usage.CostMicros)
}

func TestVertexTokenIsRenewedAfterItExpires(t *testing.T) {
	stub := newCloudStub(t)
	// Tokens that expire within oauth2's early-refresh window are renewed
	// on the next call.
	stub.expiresIn = 1
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict", answer(t, "vertex/messages.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.authorizedUserJSON())

	for i := 1; i <= 2; i++ {
		resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-vertex", false), nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)
		got := stub.call(i - 1)
		assert.Equal(t, "Bearer "+accessTokenStem+strconv.Itoa(i), got.header.Get("Authorization"))
		assert.Equal(t, gcpProject, got.header.Get("X-Goog-User-Project"), "user credentials bill the upstream's project")
	}
	assert.Equal(t, 2, stub.minted())
	assertJSONFile(t, "vertex/messages.request.json", stub.call(0).body)
	f.waitUsage(t, 2)
	rec := f.usage.last(t)
	assert.EqualValues(t, 2000, rec.Usage.CacheWriteTokens)
	// 1000*4 + 500*20 + 2000*5 (5-minute writes at 1.25 times input).
	assert.EqualValues(t, 24000, rec.Usage.CostMicros)

	// A refresh token the endpoint refuses is about the gateway's
	// credential: upstream_auth, and nothing of the answer is told.
	stub.mu.Lock()
	stub.refuse = true
	stub.mu.Unlock()
	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-vertex", false), nil)
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode, body)
	assert.Contains(t, body, "the upstream refused the gateway's key")
	f.waitUsage(t, 3)
	assert.Equal(t, OutcomeUpstreamAuth, f.usage.last(t).Error)
	cloudNoLeak(t, f, body)
}

func TestVertexRerank(t *testing.T) {
	stub := newCloudStub(t)
	stub.on("/v1/projects/"+gcpProject+"/locations/global/rankingConfigs/default_ranking_config:rank", answer(t, "vertex/rank.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	r := f.do(t, f.admin, http.MethodPost, "/v1/rerank", map[string]any{"model": "vertex-rerank", "query": secretQuery, "documents": []string{secretText, "two", "three"}}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans RerankResponse
	r.decode(t, &ans)
	assert.Equal(t, []RerankResult{{Index: 1, RelevanceScore: 0.88}, {Index: 2, RelevanceScore: 0.31}, {Index: 0, RelevanceScore: 0}}, ans.Results,
		"a record without a score scored 0")
	assertJSONFile(t, "vertex/rank.request.json", stub.call(0).body)
	f.waitUsage(t, 1)
	assert.EqualValues(t, 1000, f.usage.last(t).Usage.CostMicros)
	cloudNoLeak(t, f, r.body)
}

func TestVertexMessagesStream(t *testing.T) {
	stub := newCloudStub(t)
	sse := readTestdata(t, "vertex/messages-stream.sse")
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:streamRawPredict", func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = w.Write(sse)
	})
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-vertex", true), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	want := strings.Replace(string(sse), `"usage":{"output_tokens":50}`, `"usage":{"output_tokens":50,"cost_micros":1400}`, 1)
	assert.Equal(t, want, body, "Vertex's server-sent events pass as they came, pings included, the gateway's cost in the last usage")
	var sent map[string]any
	require.NoError(t, json.Unmarshal(stub.call(0).body, &sent))
	assert.Equal(t, true, sent["stream"])
	assert.Equal(t, vertexAnthropicVersion, sent["anthropic_version"])
	assert.NotContains(t, sent, "model")
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Empty(t, rec.Error)
	assert.EqualValues(t, 50, rec.Usage.OutputTokens)
	cloudNoLeak(t, f)
}

func TestVertexChat(t *testing.T) {
	stub := newCloudStub(t)
	stub.on(vertexBase+"/endpoints/openapi/chat/completions", answer(t, "vertex/chat.response.json", nil))
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"gemini-chat","messages":[{"role":"user","content":"`+secretQuery+`"}],"max_tokens":32}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	assertJSONFile(t, "vertex/chat.request.json", stub.call(0).body)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.EqualValues(t, 20, rec.Usage.InputTokens)
	assert.EqualValues(t, 0, rec.Usage.CostMicros, "no prices: unknown, recorded as 0")
	cloudNoLeak(t, f)
}

// ---- Both --------------------------------------------------------------------------

func TestCloudCountTokensIsNotOffered(t *testing.T) {
	stub := newCloudStub(t)
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)
	for _, alias := range []string{"claude-bedrock", "claude-vertex"} {
		resp, body := f.post(t, f.admin, "/v1/messages/count_tokens", messagesFor(alias, false), nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, body)
		var e AnthropicErrorBody
		require.NoError(t, json.Unmarshal([]byte(body), &e), body)
		assert.Equal(t, "invalid_request_error", e.Error.Type)
		assert.Equal(t, "count_tokens is not offered by this upstream", e.Error.Message)
	}
	assert.Zero(t, stub.count())
}

// A credential that does not parse fails the call with kind credential;
// the alias's fallback serves it, and the upstreams view says why. A 429
// from a cloud falls back too.
func TestCloudFallbacks(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict", answer(t, "vertex/messages.response.json", nil))
	stub.on(vertexBase+"/endpoints/openapi/chat/completions", answer(t, "vertex/chat.response.json", nil))
	stub.on("/openai/v1/chat/completions", func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"`+upstreamEcho+`"}`)
	})
	f := cloudFixture(t, stub, func(o *Options) {
		a := o.Config.Aliases["claude-bedrock"]
		a.Fallback = "claude-vertex"
		o.Config.Aliases["claude-bedrock"] = a
		c := o.Config.Aliases["gpt-bedrock"]
		c.Fallback = "gemini-chat"
		o.Config.Aliases["gpt-bedrock"] = c
	})
	f.vault.set("vertex", stub.serviceAccountJSON(t))
	// Looks like neither an API key nor an access key: braces, no JSON.
	f.vault.set("bedrock", "{"+awsSecretKey)

	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-bedrock", false), nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, "claude-vertex", rec.Alias, "the fallback served it")
	assert.Equal(t, "vertex", rec.Provider)
	assert.Contains(t, f.logs.all(), `"fallbackAfter":"credential"`)

	ups := upstreamsOf(t, f)
	assert.Equal(t, OutcomeCredential, ups["bedrock"].KeyProblem)
	assert.Equal(t, OutcomeCredential, ups["bedrock"].LastError)

	// Without a fallback the caller gets a 502 naming the kind only.
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "cohere-embed", "input": secretText}, false)
	assert.Equal(t, http.StatusBadGateway, r.status, r.body)
	assert.Contains(t, r.body, "(credential)")
	assert.Equal(t, 1, stub.count(), "only the fallback's call reached a cloud")

	// A 429 from Bedrock's chat endpoint falls back to Vertex.
	f.vault.set("bedrock", bedrockAPIKey)
	resp, body = f.post(t, f.admin, "/v1/chat/completions", `{"model":"gpt-bedrock","messages":[]}`, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode, body)
	assert.Equal(t, "/openai/v1/chat/completions", stub.call(1).path)
	assert.Equal(t, vertexBase+"/endpoints/openapi/chat/completions", stub.call(2).path)
	f.waitUsage(t, 3)
	assert.Equal(t, "gemini-chat", f.usage.last(t).Alias)
	cloudNoLeak(t, f, r.body)
}

// An embeddings or rerank alias falls back too: here a Bedrock upstream
// that answers 503 to one in another region serving the same model.
func TestCloudEmbeddingsFallBack(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/model/cohere.embed-v4%3A0/invoke", func(w http.ResponseWriter, req cloudReq) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, upstreamEcho)
	})
	stub.on("/b/model/cohere.embed-v4%3A0/invoke", answer(t, "bedrock/cohere-embed.response.json", nil))
	f := cloudFixture(t, stub, func(o *Options) {
		o.Config.Upstreams["bedrock-b"] = Upstream{Kind: KindBedrock, Region: "us-east-1", BaseURL: stub.URL + "/b", Credential: "bedrock", Timeout: 2 * time.Second}
		a := o.Config.Aliases["cohere-embed"]
		a.Fallback = "cohere-embed-b"
		o.Config.Aliases["cohere-embed"] = a
		a.Upstream, a.Fallback = "bedrock-b", ""
		o.Config.Aliases["cohere-embed-b"] = a
	})
	f.vault.set("bedrock", bedrockAPIKey)
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "cohere-embed", "input": []string{secretText, "two"}}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, 2, stub.count())
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Equal(t, "cohere-embed-b", rec.Alias)
	assert.Equal(t, "bedrock-b", rec.Provider)
	ups := upstreamsOf(t, f)
	assert.Equal(t, "status_503", ups["bedrock"].LastError)
	cloudNoLeak(t, f, r.body)
}

// A cloud's error on the messages route reaches the caller in Anthropic's
// shape with the cloud's status.
func TestCloudMessagesErrorInAnthropicShape(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke", func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"prompt is too long"}`)
	})
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)
	resp, body := f.post(t, f.admin, "/v1/messages", messagesFor("claude-bedrock", false), nil)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	var e AnthropicErrorBody
	require.NoError(t, json.Unmarshal([]byte(body), &e), body)
	assert.Equal(t, "error", e.Type)
	assert.Equal(t, "invalid_request_error", e.Error.Type)
	assert.Equal(t, "prompt is too long", e.Error.Message)
}

func TestCloudUpstreamsView(t *testing.T) {
	stub := newCloudStub(t)
	f := cloudFixture(t, stub, func(o *Options) {
		o.Config.Upstreams["bedrock-eu"] = Upstream{Kind: KindBedrock, Region: "eu-central-1", Credential: "bedrock-eu", MonthlyLimitUSD: "50"}
		o.Config.Upstreams["vertex-global"] = Upstream{Kind: KindVertex, Project: gcpProject, Location: "global", Credential: "vertex-global"}
		o.Config.Aliases["unpriced"] = Alias{Type: TypeMessages, Upstream: "bedrock-eu", Model: "anthropic.claude-haiku-5-5-v1:0"}
	})
	f.vault.set("bedrock", bedrockAPIKey)
	f.vault.set("vertex", `{"type":"external_account","credential_source":{"executable":{"command":"/bin/true"}}}`)
	f.vault.set("vertex-global", stub.authorizedUserJSON())

	ups := upstreamsOf(t, f)
	eu := ups["bedrock-eu"]
	assert.Equal(t, KindBedrock, eu.Kind)
	assert.Equal(t, "eu-central-1", eu.Region)
	assert.Equal(t, "https://bedrock-runtime.eu-central-1.amazonaws.com", eu.BaseURL)
	assert.False(t, eu.ProviderPolicy)
	assert.Equal(t, OutcomeNoKey, eu.KeyProblem)
	assert.Equal(t, []string{"unpriced"}, eu.UnpricedAliases, "the view says whose price is unknown")
	require.NotNil(t, eu.Balance, "monthly_limit_usd works as for any upstream")
	assert.Equal(t, BalanceEstimate, eu.Balance.Source)

	g := ups["vertex-global"]
	assert.Equal(t, "https://aiplatform.googleapis.com", g.BaseURL)
	assert.Equal(t, gcpProject, g.Project)
	assert.Equal(t, "global", g.Location)
	assert.True(t, g.KeyPresent)
	assert.Empty(t, g.KeyProblem)
	assert.Nil(t, g.Balance, "the balance is never read from a cloud")

	assert.Equal(t, OutcomeCredential, ups["vertex"].KeyProblem, "an external account is refused")
	assert.Equal(t, "us-central1", ups["vertex"].Location)
	assert.Empty(t, ups["bedrock"].KeyProblem)
	assert.Empty(t, ups["bedrock"].UnpricedAliases)
	assert.Equal(t, []string{"gemini-chat"}, ups["vertex"].UnpricedAliases)
	assert.Zero(t, stub.count(), "the view calls no cloud")
	cloudNoLeak(t, f)
}

func TestCloudConfigValidation(t *testing.T) {
	cfg := baseConfig("https://example.com")
	cfg.Upstreams["b1"] = Upstream{Kind: KindBedrock, Credential: "b", ProviderPolicy: new(true), BalanceAPI: BalanceOpenRouter, Project: "p"}
	cfg.Upstreams["b2"] = Upstream{Kind: KindBedrock, Region: "US East 1", BaseURL: "nats://svc/api/v1"}
	cfg.Upstreams["v1"] = Upstream{Kind: KindVertex, Credential: "v", Region: "us-east-1"}
	cfg.Upstreams["v2"] = Upstream{Kind: KindVertex, Credential: "v", Project: "Bad_Project", Location: "us central"}
	cfg.Upstreams["o1"] = Upstream{Kind: KindOpenAICompatible, BaseURL: "https://example.com/v1", Region: "us-east-1"}
	cfg.Aliases["bm"] = Alias{Type: TypeEmbedding, Upstream: "b1", Model: "mistral.embed-hunter1", ZDR: true}
	cfg.Aliases["vm"] = Alias{Type: TypeRerank, Upstream: "v1", Model: "m", Providers: []string{"x"}, DataCollection: DataCollectionAllow}
	cfg.Aliases["px"] = Alias{Type: TypeRerank, Upstream: "v1", Model: "m", Prices: Prices{Request: "hunter2"}}
	err := cfg.Validate()
	require.Error(t, err)
	for _, want := range []string{
		"gateway_server.upstreams.b1.provider_policy",
		"gateway_server.upstreams.b1.balance_api must be none",
		"gateway_server.upstreams.b1.region is required",
		"gateway_server.upstreams.b1: project and location apply to a vertex upstream",
		"gateway_server.upstreams.b2.credential is required",
		"gateway_server.upstreams.b2.region must be an AWS region",
		"gateway_server.upstreams.b2.base_url must be an http or https URL",
		"gateway_server.upstreams.v1.project is required",
		"gateway_server.upstreams.v1.location is required",
		"gateway_server.upstreams.v1.region applies to a bedrock upstream",
		"gateway_server.upstreams.v2.project must be a Google Cloud project id",
		"gateway_server.upstreams.v2.location must be a Google Cloud location",
		"gateway_server.upstreams.o1.region applies to a bedrock or vertex upstream only",
		"gateway_server.aliases.bm: data_collection, zdr and providers do not apply",
		"gateway_server.aliases.bm.model must be a Cohere Embed",
		"gateway_server.aliases.vm: data_collection, zdr and providers do not apply",
		"gateway_server.aliases.px.prices.request",
	} {
		assert.Contains(t, err.Error(), want)
	}
	for _, secret := range []string{"hunter1", "hunter2", "Bad_Project", "US East 1"} {
		assert.NotContains(t, err.Error(), secret)
	}

	ok := baseConfig("https://example.com")
	ok.Upstreams["bedrock"] = Upstream{Kind: KindBedrock, Region: "us-east-1", Credential: "b", ProviderPolicy: new(false), MonthlyLimitUSD: "100"}
	ok.Upstreams["vertex"] = Upstream{Kind: KindVertex, Project: "example.com:my-project", Location: "global", Credential: "v", BaseURL: "https://private.example.com"}
	for name, a := range map[string]Alias{
		"e1": {Type: TypeEmbedding, Upstream: "bedrock", Model: "us.cohere.embed-v4:0"},
		"e2": {Type: TypeEmbedding, Upstream: "bedrock", Model: "amazon.titan-embed-text-v2:0"},
		"e3": {Type: TypeEmbedding, Upstream: "vertex", Model: "gemini-embedding-001"},
		"r1": {Type: TypeRerank, Upstream: "bedrock", Model: "amazon.rerank-v1:0", Prices: Prices{Request: "0.001"}},
		"m1": {Type: TypeMessages, Upstream: "vertex", Model: "claude@x", Fallback: "m2"},
		"m2": {Type: TypeMessages, Upstream: "bedrock", Model: "anthropic.claude"},
		"c1": {Type: TypeChat, Upstream: "vertex", Model: "gemini-2.5-pro"},
	} {
		ok.Aliases[name] = a
	}
	require.NoError(t, ok.Validate())
}

func TestCloudCredentialParsing(t *testing.T) {
	for _, v := range []string{bedrockAPIKey, ` {"api_key":"k"} `, `{"access_key_id":"a","secret_access_key":"s"}`, `{"access_key_id":"a","secret_access_key":"s","session_token":"t"}`} {
		_, ok := parseBedrockCredential(v)
		assert.True(t, ok, v)
	}
	for _, v := range []string{"", "two words", `{"api_key":""}`, `{"access_key_id":"a"}`, `{"api_key":"k","access_key_id":"a","secret_access_key":"s"}`, `{bad`, "key\x00"} {
		_, ok := parseBedrockCredential(v)
		assert.False(t, ok, v)
	}
	stub := newCloudStub(t)
	c, ok := parseVertexCredential(stub.serviceAccountJSON(t), gcpProject)
	assert.True(t, ok)
	assert.Empty(t, c.quotaProject)
	c, ok = parseVertexCredential(`{"type":"authorized_user","client_id":"i","client_secret":"s","refresh_token":"r","quota_project_id":"billing-project"}`, gcpProject)
	assert.True(t, ok)
	assert.Equal(t, "billing-project", c.quotaProject)
	for _, v := range []string{
		`{}`, `not json`,
		`{"type":"service_account","client_email":"e","private_key":"not a key"}`,
		`{"type":"authorized_user","client_id":"i","client_secret":"s"}`,
		`{"type":"external_account","audience":"a"}`,
		`{"type":"authorized_user","client_id":"i","client_secret":"s","refresh_token":"r","token_uri":"file:///etc/passwd"}`,
	} {
		_, ok := parseVertexCredential(v, gcpProject)
		assert.False(t, ok, v)
	}
}

func TestCloudBody(t *testing.T) {
	out, err := cloudBody([]byte(`{"model":"m", "stream" :true,"system":[{"a": 1}],"anthropic_version":"old","x":null}`), []string{"model", "stream"}, "new", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"system":[{"a": 1}],"x":null,"anthropic_version":"new"}`, string(out), "values keep their bytes")
	out, err = cloudBody([]byte(`{"model":"m"}`), []string{"model"}, "v", nil)
	require.NoError(t, err)
	assert.Equal(t, `{"anthropic_version":"v"}`, string(out))
	_, err = cloudBody([]byte(`[1]`), nil, "v", nil)
	assert.Error(t, err)
	assert.Equal(t, "cohere.embed-v4%3A0", awsEscape("cohere.embed-v4:0"))
	assert.Equal(t, "arn%3Aaws%3Abedrock%3Aus-east-1%3A123%3Aapplication-inference-profile%2Fabc", awsEscape("arn:aws:bedrock:us-east-1:123:application-inference-profile/abc"))
}

func TestRequestPrice(t *testing.T) {
	r := Prices{Request: "0.002"}.Rates()
	assert.True(t, r.Known)
	assert.EqualValues(t, 2000, r.Cost(TokenCounts{}))
	r = Prices{Input: "1", Output: "2", Request: "0.5"}.Rates()
	assert.EqualValues(t, 1000+500_000, r.Cost(TokenCounts{Input: 1000}))
	require.NoError(t, Config{Aliases: map[string]Alias{}, Upstreams: map[string]Upstream{}}.Validate())
}
