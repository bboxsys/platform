package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/rag"
	"github.com/bboxsys/platform/ai/rank"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Secrets and contents the tests look for in every error, log line and
// usage record.
const (
	upstreamKey  = "sk-or-upstream-secret-0001"
	secretText   = "the-secret-text-of-a-document"
	secretQuery  = "the-secret-search-query"
	upstreamEcho = "upstream-echoes-the-request"
)

// ---- Identities ------------------------------------------------------------

type identities struct {
	users    map[string]*user.User
	accounts map[string]bool
}

func (ids *identities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	u, ok := ids.users[publicKey]
	if !ok || u.AccountID != accountID {
		return &user.User{}, nil
	}
	return u, nil
}

func (ids *identities) GetAccountByID(id string) (user.Account, error) {
	if ids.accounts[id] {
		return user.Account{ID: id}, nil
	}
	return user.Account{}, errors.New("no such account")
}

type account struct {
	id string
	kp nkeys.KeyPair
}

func newAccount(t *testing.T) account {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	id, _ := kp.PublicKey()
	return account{id: id, kp: kp}
}

// identity is a signed-in user, agent or service with its bearer.
type identity struct {
	account  string
	key      string // NATS public key
	identity string // the grant key
	token    string
}

// mint registers an identity in ids and returns its bearer. A user has an
// email; an agent (machine) has none on record. No password is set: the
// gateway never reads one, and hashing it at the product's cost made each
// fixture take a second.
func mint(t *testing.T, ids *identities, a account, email string, machine bool, roles ...string) identity {
	t.Helper()
	u, _, err := user.NewUser(&user.UserConfig{Email: email, AccountID: a.id, Roles: roles}, a.kp)
	require.NoError(t, err)
	tok, err := user.NewUserToken(u, 5, a.kp)
	require.NoError(t, err)
	rec := *u
	id := u.ID
	if machine {
		rec = user.User{UserBase: u.UserBase, FirstName: "host-1"}
		id = u.PublicKey
	}
	ids.users[u.PublicKey] = &rec
	return identity{account: a.id, key: u.PublicKey, identity: id, token: tok.String()}
}

// ---- Key vault -----------------------------------------------------------

type vault struct {
	mu    sync.Mutex
	keys  map[string]string
	types map[string]string
}

func newVault() *vault { return &vault{keys: map[string]string{}, types: map[string]string{}} }

func (v *vault) Key(_ context.Context, name string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	typ, ok := v.types[name]
	switch {
	case !ok:
		return "", fmt.Errorf("credential %q: %w", name, ErrNoKey)
	case typ != ai.ResourceTypeUpstream:
		return "", fmt.Errorf("credential %q: %w", name, ErrKeyType)
	}
	return v.keys[name], nil
}

func (v *vault) Import(_ context.Context, name, value string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if typ, ok := v.types[name]; ok && typ != ai.ResourceTypeUpstream {
		return fmt.Errorf("credential %q: %w", name, ErrKeyType)
	}
	v.types[name] = ai.ResourceTypeUpstream
	v.keys[name] = value
	return nil
}

func (v *vault) set(name, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.types[name] = ai.ResourceTypeUpstream
	v.keys[name] = value
}

// ---- Stand-in upstream -----------------------------------------------------

type upstreamStub struct {
	*httptest.Server
	mu       sync.Mutex
	bodies   []map[string]any
	auth     []string
	status   int           // answer this status instead of 200
	delay    time.Duration // sleep before answering
	native   int           // embedding length to answer; 0 answers what was asked, else 8
	cost     string        // usage.cost as JSON
	echoBody bool          // put the request in a failed answer's body
}

func newUpstreamStub(t *testing.T) *upstreamStub {
	u := &upstreamStub{cost: "0.000123"}
	u.Server = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.Close)
	return u
}

func (u *upstreamStub) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	u.mu.Lock()
	u.bodies = append(u.bodies, body)
	u.auth = append(u.auth, r.Header.Get("Authorization"))
	status, delay, native, cost, echo := u.status, u.delay, u.native, u.cost, u.echoBody
	u.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.WriteHeader(status)
		if echo {
			_, _ = w.Write([]byte(upstreamEcho + string(raw)))
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/embeddings":
		inputs, _ := body["input"].([]any)
		n := native
		if n == 0 {
			n = 8
			if d, ok := body["dimensions"].(float64); ok {
				n = int(d)
			}
		}
		data := []map[string]any{}
		// Answer in reverse order to prove placement by index.
		for i := len(inputs) - 1; i >= 0; i-- {
			v := make([]float64, n)
			for j := range v {
				v[j] = float64(i + j + 1)
			}
			data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": v})
		}
		_, _ = fmt.Fprintf(w, `{"object":"list","data":%s,"model":%q,"usage":{"prompt_tokens":%d,"total_tokens":%d,"cost":%s}}`,
			mustJSON(data), body["model"], 7*len(inputs), 7*len(inputs), cost)
	case "/v1/rerank":
		docs, _ := body["documents"].([]any)
		results := []map[string]any{}
		for i := range docs {
			results = append(results, map[string]any{"index": i, "relevance_score": float64(i) / 10, "document": map[string]any{"text": docs[i]}})
		}
		_, _ = fmt.Fprintf(w, `{"model":%q,"results":%s,"usage":{"total_tokens":42,"cost":%s}}`, body["model"], mustJSON(results), cost)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (u *upstreamStub) last() (map[string]any, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return nil, ""
	}
	return u.bodies[len(u.bodies)-1], u.auth[len(u.auth)-1]
}

func (u *upstreamStub) calls() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.bodies)
}

func (u *upstreamStub) set(f func(*upstreamStub)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f(u)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// ---- Captures ----------------------------------------------------------------

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCapture) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(data))
	return nil
}
func (l *logCapture) IsConnected() bool { return true }

func (l *logCapture) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type usageCapture struct {
	mu      sync.Mutex
	records []usage.Record
}

func (u *usageCapture) PutRecord(r usage.Record) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.records = append(u.records, r)
	return nil
}
func (u *usageCapture) PutHeartbeat(usage.Heartbeat) error { return nil }

func (u *usageCapture) last(t *testing.T) usage.Record {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	require.NotEmpty(t, u.records)
	return u.records[len(u.records)-1]
}

func (u *usageCapture) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.records)
}

// ---- The gateway under test -------------------------------------------------

type fixture struct {
	gw       *Server
	http     *httptest.Server
	up       *upstreamStub
	vault    *vault
	ids      *identities
	logs     *logCapture
	usage    *usageCapture
	home     account
	admin    identity // administrator of the gateway's account
	user     identity // a user with a stored grant on embed
	agent    identity // an agent with a static grant on rerank
	nobody   identity // a user with no grant
	tenant   identity // an administrator of another trusted account
	stranger identity // a user of an untrusted account
}

func testCert(t *testing.T) (keyPEM, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func baseConfig(upstreamURL string) Config {
	return Config{
		Upstreams: map[string]Upstream{
			"openrouter": {Kind: KindOpenAICompatible, BaseURL: upstreamURL + "/v1", Credential: "openrouter", Timeout: 2 * time.Second},
			"local":      {Kind: KindOpenAICompatible, BaseURL: upstreamURL + "/v1", ProviderPolicy: new(false)},
		},
		Aliases: map[string]Alias{
			"embed":       {Type: TypeEmbedding, Upstream: "openrouter", Model: "mongodb/voyage-4", Dimensions: 4, InputType: InputTypeDocument, ZDR: true, Providers: []string{"primeintellect", "deepinfra"}},
			"embed-free":  {Type: TypeEmbedding, Upstream: "openrouter", Model: "qwen/qwen3-embedding-8b", DataCollection: DataCollectionAllow},
			"embed-local": {Type: TypeEmbedding, Upstream: "local", Model: "nomic"},
			"rerank":      {Type: TypeRerank, Upstream: "openrouter", Model: "mongodb/rerank-3"},
		},
	}
}

func newFixture(t *testing.T, mutate ...func(*Options)) *fixture {
	t.Helper()
	f := &fixture{
		up:    newUpstreamStub(t),
		vault: newVault(),
		ids:   &identities{users: map[string]*user.User{}, accounts: map[string]bool{}},
		logs:  &logCapture{},
		usage: &usageCapture{},
		home:  newAccount(t),
	}
	other := newAccount(t)
	untrusted := newAccount(t)
	f.ids.accounts[f.home.id] = true
	f.ids.accounts[other.id] = true
	f.admin = mint(t, f.ids, f.home, "admin@example.com", false, user.RoleAdministrator)
	f.user = mint(t, f.ids, f.home, "user@example.com", false)
	f.agent = mint(t, f.ids, f.home, "agent@example.com", true, user.RoleAdministrator)
	f.nobody = mint(t, f.ids, f.home, "nobody@example.com", false)
	f.tenant = mint(t, f.ids, other, "tenant-admin@example.com", false, user.RoleAdministrator)
	f.stranger = mint(t, f.ids, untrusted, "stranger@example.com", false, user.RoleAdministrator)
	f.vault.set("openrouter", upstreamKey)

	keyPEM, certPEM := testCert(t)
	o := Options{
		Server: &server.ServerOptions{
			Application: "unit_testing", Component: ServiceName,
			PrivateKey: keyPEM, Certificate: certPEM, CA: certPEM,
		},
		Config:         baseConfig(f.up.URL),
		AdminAccountID: f.home.id,
		IdentityStore:  f.ids,
		TrustedKeys:    []string{other.id},
		StorePath:      filepath.Join(t.TempDir(), "gateway.db"),
		Keys:           f.vault,
		Grants:         map[string][]string{f.agent.identity: {"rerank"}},
		UsageLocal:     f.usage,
	}
	for _, m := range mutate {
		m(&o)
	}
	gw, err := NewServer(o)
	require.NoError(t, err)
	gw.Logger.AttachPublisher(f.logs, "gateway", 1_000_000)
	f.gw = gw
	f.http = httptest.NewServer(gw.Srv.Handler)
	t.Cleanup(func() {
		f.http.Close()
		gw.Close()
	})
	require.NoError(t, gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"embed", "embed-local"}}))
	return f
}

type reply struct {
	status int
	body   string
}

func (r reply) decode(t *testing.T, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(r.body), v), r.body)
}

// do sends a request as id; header sets X-Blackbox-AccountID.
func (f *fixture) do(t *testing.T, id identity, method, path string, body any, header bool) reply {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader([]byte(mustJSON(body)))
	}
	req, err := http.NewRequest(method, f.http.URL+path, rd)
	require.NoError(t, err)
	if id.token != "" {
		req.Header.Set("Authorization", "Bearer "+id.token)
	}
	if header {
		req.Header.Set(AccountHeader, id.account)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, body: string(raw)}
}

// noLeak fails when any secret appears in the logs, the usage records or
// the given answer bodies.
func (f *fixture) noLeak(t *testing.T, bodies ...string) {
	t.Helper()
	f.usage.mu.Lock()
	recs := mustJSON(f.usage.records)
	f.usage.mu.Unlock()
	everything := strings.Join(append([]string{f.logs.all(), recs}, bodies...), "\n")
	for _, s := range []string{upstreamKey, secretText, secretQuery, upstreamEcho, f.up.URL} {
		assert.NotContains(t, everything, s)
	}
}

// ---- Config -----------------------------------------------------------------

func TestParseConfig(t *testing.T) {
	cfg, unknown, err := ParseConfig(map[string]any{
		"host":               "127.0.0.1",
		"port":               9930,
		"trusted_accounts":   []any{"A"},
		"trust_all_accounts": true,
		"nats_api":           true,
		"surprise":           1,
		"upstreams": map[string]any{
			"openrouter": map[string]any{
				"kind": "openai_compatible", "base_url": "https://openrouter.ai/api/v1", "credential": "openrouter",
				"credential_file": "/run/secrets/key", "timeout": "30s", "provider_policy": false, "colour": "blue",
			},
		},
		"aliases": map[string]any{
			"embed": map[string]any{
				"type": "embedding", "upstream": "openrouter", "model": "qwen/qwen3-embedding-8b", "dimensions": 1024,
				"input_type": "document", "data_collection": "deny", "zdr": true, "providers": []any{"primeintellect", "deepinfra"},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	assert.Equal(t, []string{"surprise", "upstreams[openrouter].colour"}, unknown)
	up := cfg.Upstreams["openrouter"]
	assert.Equal(t, 30*time.Second, up.Timeout)
	assert.False(t, up.SendsProviderPolicy())
	assert.Equal(t, "/run/secrets/key", up.CredentialFile)
	a := cfg.Aliases["embed"]
	assert.Equal(t, 1024, a.Dimensions)
	assert.Equal(t, []string{"primeintellect", "deepinfra"}, a.Providers)
	assert.True(t, a.ZDR)
	assert.Equal(t, DefaultUpstreamTimeout, Upstream{}.TimeoutOrDefault())
	assert.True(t, Upstream{}.SendsProviderPolicy())
	assert.Equal(t, DataCollectionDeny, Alias{}.DataPolicy())
}

func TestValidateNamesKeysNotValues(t *testing.T) {
	cfg := Config{
		Upstreams: map[string]Upstream{
			"bad":     {Kind: "hunter8", BaseURL: "https://user:hunter2@example.com/v1?key=hunter3", Credential: "a/b"},
			"Upper":   {Kind: KindOpenAICompatible, BaseURL: "https://example.com/v1"},
			"nofile":  {Kind: KindOpenAICompatible, BaseURL: "https://example.com/v1", CredentialFile: "/secret/path-hunter4"},
			"timeout": {Kind: KindOpenAICompatible, BaseURL: "ftp://example.com", Timeout: -1},
		},
		Aliases: map[string]Alias{
			"r":  {Type: TypeRerank, Upstream: "bad", Model: "m", Dimensions: 3, InputType: "query"},
			"e":  {Type: TypeEmbedding, Upstream: "missing", Model: "", InputType: "hunter5", DataCollection: "hunter6", Providers: []string{"Hunter7"}},
			"t":  {Type: "hunter9", Upstream: "bad", Model: "m"},
			"p2": {Type: TypeEmbedding, Upstream: "bad", Model: "m", Providers: []string{"a", "a"}},
		},
	}
	err := cfg.Validate()
	require.Error(t, err)
	msg := err.Error()
	for _, want := range []string{
		"gateway_server.upstreams.bad.kind", "gateway_server.upstreams.bad.base_url", "gateway_server.upstreams.bad.credential",
		"an upstream name", "gateway_server.upstreams.nofile.credential_file", "gateway_server.upstreams.timeout.timeout",
		"gateway_server.upstreams.timeout.base_url", "gateway_server.aliases.r.dimensions", "gateway_server.aliases.r.input_type",
		"gateway_server.aliases.e.upstream", "gateway_server.aliases.e.model", "gateway_server.aliases.e.input_type",
		"gateway_server.aliases.e.data_collection", "gateway_server.aliases.e.providers", "gateway_server.aliases.t.type",
		"gateway_server.aliases.p2.providers lists a provider twice",
	} {
		assert.Contains(t, msg, want)
	}
	for _, secret := range []string{"hunter2", "hunter3", "hunter4", "hunter5", "hunter6", "Hunter7", "hunter8", "hunter9"} {
		assert.NotContains(t, msg, secret)
	}
}

// ---- Model routes ------------------------------------------------------------

func TestEmbeddingsAppliesTheAlias(t *testing.T) {
	f := newFixture(t)
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": []string{secretText, "two", "three"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans EmbeddingResponse
	r.decode(t, &ans)
	assert.Equal(t, "list", ans.Object)
	assert.Equal(t, "mongodb/voyage-4", ans.Model, "the upstream model, never the alias")
	require.Len(t, ans.Data, 3)
	for i, d := range ans.Data {
		assert.Equal(t, i, d.Index)
		assert.Equal(t, "embedding", d.Object)
		var v []float64
		require.NoError(t, json.Unmarshal(d.Embedding, &v))
		assert.Len(t, v, 4)
		assert.Equal(t, float64(i+1), v[0], "placed by index")
	}
	assert.Equal(t, int64(21), ans.Usage.PromptTokens)

	body, auth := f.up.last()
	assert.Equal(t, "Bearer "+upstreamKey, auth)
	assert.Equal(t, "mongodb/voyage-4", body["model"])
	assert.Equal(t, float64(4), body["dimensions"])
	assert.Equal(t, "document", body["input_type"])
	assert.Equal(t, "float", body["encoding_format"])
	assert.Equal(t, map[string]any{
		"data_collection": "deny", "zdr": true,
		"order": []any{"primeintellect", "deepinfra"}, "only": []any{"primeintellect", "deepinfra"}, "allow_fallbacks": false,
	}, body["provider"])

	// A single string is one input.
	r = f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "one", "dimensions": 4, "input_type": "document"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	r.decode(t, &ans)
	require.Len(t, ans.Data, 1)
	f.noLeak(t)
}

func TestEmbeddingsFixedParametersAndValidation(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"dimensions differ", map[string]any{"model": "embed", "input": "x", "dimensions": 8}},
		{"input type differs", map[string]any{"model": "embed", "input": "x", "input_type": "query"}},
		{"input type unknown", map[string]any{"model": "embed-local", "input": "x", "input_type": "passage"}},
		{"negative dimensions", map[string]any{"model": "embed-local", "input": "x", "dimensions": -1}},
		{"base64", map[string]any{"model": "embed", "input": "x", "encoding_format": "base64"}},
		{"no input", map[string]any{"model": "embed"}},
		{"empty input", map[string]any{"model": "embed", "input": []string{}}},
		{"numbers", map[string]any{"model": "embed", "input": []int{1, 2}}},
		{"too many", map[string]any{"model": "embed", "input": make([]string, MaxInputs+1)}},
		{"wrong type", map[string]any{"model": "rerank", "input": "x"}},
	} {
		if tc.name == "wrong type" {
			r := f.do(t, f.admin, "POST", "/v1/embeddings", tc.body, true)
			assert.Equal(t, http.StatusBadRequest, r.status, tc.name)
			continue
		}
		r := f.do(t, f.user, "POST", "/v1/embeddings", tc.body, true)
		assert.Equal(t, http.StatusBadRequest, r.status, "%s: %s", tc.name, r.body)
	}
	assert.Equal(t, 0, f.up.calls(), "no invalid call reaches the upstream")

	// Without a fixed value the caller's goes through.
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed-local", "input": "x", "dimensions": 6, "input_type": "query"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	body, auth := f.up.last()
	assert.Equal(t, float64(6), body["dimensions"])
	assert.Equal(t, "query", body["input_type"])
	assert.Equal(t, "", auth, "an upstream without a credential gets no key")
	assert.NotContains(t, body, "provider", "provider_policy false sends no provider object")
}

func TestDataPolicyCannotBeLoosened(t *testing.T) {
	f := newFixture(t)
	loose := map[string]any{"data_collection": "allow", "zdr": false, "allow_fallbacks": true}
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x", "provider": loose}, true)
	assert.Equal(t, http.StatusBadRequest, r.status)
	r = f.do(t, f.agent, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}, "provider": loose}, true)
	assert.Equal(t, http.StatusBadRequest, r.status)
	assert.Equal(t, 0, f.up.calls())

	// The alias's own policy: allow is sent only where the alias says so.
	r = f.do(t, f.admin, "POST", "/v1/embeddings", map[string]any{"model": "embed-free", "input": "x"}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	body, _ := f.up.last()
	assert.Equal(t, map[string]any{"data_collection": "allow"}, body["provider"])
	r = f.do(t, f.agent, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	body, _ = f.up.last()
	assert.Equal(t, map[string]any{"data_collection": "deny"}, body["provider"])
}

func TestFixedDimensionsAreAGuarantee(t *testing.T) {
	f := newFixture(t)
	// The upstream ignores dimensions and answers 8 components: the
	// gateway keeps the first 4 and scales them to unit length.
	f.up.set(func(u *upstreamStub) { u.native = 8 })
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": []string{"a", "b"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans EmbeddingResponse
	r.decode(t, &ans)
	for i, d := range ans.Data {
		var v []float64
		require.NoError(t, json.Unmarshal(d.Embedding, &v))
		require.Len(t, v, 4)
		var norm float64
		for _, x := range v {
			norm += x * x
		}
		assert.InDelta(t, 1, math.Sqrt(norm), 1e-5)
		// i+1, i+2, i+3, i+4 scaled: the order is kept.
		assert.InDelta(t, float64(i+1)/float64(i+2), v[0]/v[1], 1e-5)
	}

	// A shorter vector cannot be made longer: 502.
	f.up.set(func(u *upstreamStub) { u.native = 3 })
	r = f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "a"}, true)
	assert.Equal(t, http.StatusBadGateway, r.status)
	assert.Equal(t, OutcomeMalformed, f.usage.last(t).Error)
}

func TestRerank(t *testing.T) {
	f := newFixture(t)
	docs := []string{secretText, "b", "c", "d"}
	r := f.do(t, f.agent, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": secretQuery, "documents": docs, "top_n": 2}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var ans RerankResponse
	r.decode(t, &ans)
	assert.Equal(t, "mongodb/rerank-3", ans.Model)
	require.Len(t, ans.Results, 2)
	assert.Equal(t, 3, ans.Results[0].Index)
	assert.Equal(t, 2, ans.Results[1].Index)
	assert.NotContains(t, r.body, secretText, "documents an upstream echoes are dropped")
	assert.Equal(t, int64(42), ans.Usage.TotalTokens)
	body, _ := f.up.last()
	assert.Equal(t, "mongodb/rerank-3", body["model"])
	assert.Equal(t, float64(2), body["top_n"])

	for name, b := range map[string]map[string]any{
		"no query":     {"model": "rerank", "documents": []string{"a"}},
		"no documents": {"model": "rerank", "query": "q"},
		"too many":     {"model": "rerank", "query": "q", "documents": make([]string, MaxDocuments+1)},
		"negative top": {"model": "rerank", "query": "q", "documents": []string{"a"}, "top_n": -1},
	} {
		r := f.do(t, f.agent, "POST", "/v1/rerank", b, true)
		assert.Equal(t, http.StatusBadRequest, r.status, name)
	}
	f.noLeak(t)
}

func TestModels(t *testing.T) {
	f := newFixture(t)
	names := func(id identity) []string {
		r := f.do(t, id, "GET", "/v1/models", nil, true)
		require.Equal(t, http.StatusOK, r.status, r.body)
		var list ModelList
		r.decode(t, &list)
		out := []string{}
		for _, m := range list.Data {
			assert.Equal(t, "model", m.Object)
			assert.Equal(t, "gateway", m.OwnedBy)
			out = append(out, m.ID)
		}
		return out
	}
	assert.Equal(t, []string{"embed", "embed-free", "embed-local", "rerank"}, names(f.admin))
	assert.Equal(t, []string{"embed", "embed-local"}, names(f.user))
	assert.Equal(t, []string{"rerank"}, names(f.agent))

	r := f.do(t, f.user, "GET", "/api/v1/models", nil, true)
	var list ModelList
	r.decode(t, &list)
	require.Len(t, list.Data, 2)
	assert.Equal(t, Model{ID: "embed", Object: "model", OwnedBy: "gateway", Type: TypeEmbedding, Model: "mongodb/voyage-4", Dimensions: 4}, list.Data[0])

	assert.Equal(t, http.StatusForbidden, f.do(t, f.nobody, "GET", "/v1/models", nil, true).status)
}

// ---- Callers and grants -----------------------------------------------------

func TestGrants(t *testing.T) {
	f := newFixture(t)
	embed := map[string]any{"model": "embed", "input": "x"}
	rerank := map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}
	cases := []struct {
		name   string
		id     identity
		route  string
		body   map[string]any
		status int
	}{
		{"admin calls anything", f.admin, "/v1/rerank", rerank, http.StatusOK},
		{"tenant administrator calls anything", f.tenant, "/v1/embeddings", embed, http.StatusOK},
		{"stored grant", f.user, "/v1/embeddings", embed, http.StatusOK},
		{"stored grant, other alias hidden", f.user, "/v1/rerank", rerank, http.StatusNotFound},
		{"static grant", f.agent, "/v1/rerank", rerank, http.StatusOK},
		{"agent roles do not make it an administrator", f.agent, "/v1/embeddings", embed, http.StatusNotFound},
		{"no grant", f.nobody, "/v1/embeddings", embed, http.StatusForbidden},
		{"untrusted account", f.stranger, "/v1/embeddings", embed, http.StatusUnauthorized},
		{"no token", identity{}, "/v1/embeddings", embed, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		r := f.do(t, tc.id, "POST", tc.route, tc.body, tc.id.account != "")
		assert.Equal(t, tc.status, r.status, "%s: %s", tc.name, r.body)
	}
	// A missing alias answers exactly as a hidden one.
	hidden := f.do(t, f.user, "POST", "/v1/rerank", rerank, true)
	missing := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "nope", "input": "x"}, true)
	assert.Equal(t, hidden.status, missing.status)
	assert.Equal(t, hidden.body, missing.body)

	// "*" allows every alias.
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.nobody.identity, Aliases: []string{AllAliases}}))
	assert.Equal(t, http.StatusOK, f.do(t, f.nobody, "POST", "/v1/rerank", rerank, true).status)
}

func TestAccountFromIssuerAndAPIKey(t *testing.T) {
	f := newFixture(t)
	// No X-Blackbox-AccountID: the account is the token's issuer.
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, false)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, f.user.identity, f.usage.last(t).UserID)
	assert.Equal(t, f.home.id, f.usage.last(t).AccountID)

	// The issuer must still be trusted.
	r = f.do(t, f.stranger, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, false)
	assert.Equal(t, http.StatusUnauthorized, r.status)

	// x-api-key stands for the bearer.
	req, _ := http.NewRequest("GET", f.http.URL+"/v1/models", nil)
	req.Header.Set("x-api-key", f.user.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// A forged token naming a trusted issuer fails validation.
	forged := f.user.token[:len(f.user.token)-4] + "AAAA"
	req, _ = http.NewRequest("GET", f.http.URL+"/v1/models", nil)
	req.Header.Set("x-api-key", forged)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestTrustAllAccounts(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.TrustAllAccounts = true })
	stranger := newAccount(t)
	id := mint(t, f.ids, stranger, "late@example.com", false, user.RoleAdministrator)
	// Unknown to the identity store: refused.
	assert.Equal(t, http.StatusUnauthorized, f.do(t, id, "GET", "/v1/models", nil, false).status)
	// Created later: accepted on its next request.
	f.ids.accounts[stranger.id] = true
	assert.Equal(t, http.StatusOK, f.do(t, id, "GET", "/v1/models", nil, false).status)
}

// ---- Upstream failures --------------------------------------------------------

func TestUpstreamFailures(t *testing.T) {
	f := newFixture(t)
	embed := map[string]any{"model": "embed", "input": []string{secretText}}

	f.up.set(func(u *upstreamStub) { u.status = http.StatusUnauthorized; u.echoBody = true })
	r := f.do(t, f.user, "POST", "/v1/embeddings", embed, true)
	assert.Equal(t, http.StatusBadGateway, r.status, "the upstream's 401 is about the gateway's key, never the caller's")
	assert.Equal(t, OutcomeUpstreamAuth, f.usage.last(t).Error)

	f.up.set(func(u *upstreamStub) { u.status = http.StatusTooManyRequests })
	r2 := f.do(t, f.user, "POST", "/v1/embeddings", embed, true)
	assert.Equal(t, http.StatusBadGateway, r2.status)
	assert.Equal(t, "status_429", f.usage.last(t).Error)

	f.up.set(func(u *upstreamStub) { u.status = 0; u.delay = 3 * time.Second })
	r3 := f.do(t, f.user, "POST", "/v1/embeddings", embed, true)
	assert.Equal(t, http.StatusGatewayTimeout, r3.status)
	assert.Equal(t, OutcomeTimeout, f.usage.last(t).Error)

	f.up.set(func(u *upstreamStub) { u.delay = 0 })
	f.vault.mu.Lock()
	delete(f.vault.types, "openrouter")
	f.vault.mu.Unlock()
	r4 := f.do(t, f.user, "POST", "/v1/embeddings", embed, true)
	assert.Equal(t, http.StatusServiceUnavailable, r4.status)
	assert.Equal(t, OutcomeNoKey, f.usage.last(t).Error)

	// The admin view says why.
	var ups []UpstreamStatus
	f.do(t, f.admin, "GET", "/api/v1/gateway/upstreams", nil, true).decode(t, &ups)
	require.Len(t, ups, 2)
	assert.Equal(t, "openrouter", ups[1].Name)
	assert.False(t, ups[1].KeyPresent)
	assert.Equal(t, OutcomeNoKey, ups[1].KeyProblem)
	assert.Equal(t, OutcomeNoKey, ups[1].LastError)

	// A key entered in the vault applies to the next call.
	f.vault.set("openrouter", upstreamKey)
	assert.Equal(t, http.StatusOK, f.do(t, f.user, "POST", "/v1/embeddings", embed, true).status)
	f.noLeak(t, r.body, r2.body, r3.body, r4.body)
}

// ---- Usage -----------------------------------------------------------------------

func TestUsageRecord(t *testing.T) {
	f := newFixture(t)
	r := f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": []string{secretText, "b"}}, true)
	require.Equal(t, http.StatusOK, r.status)
	rec := f.usage.last(t)
	assert.Equal(t, UsageInstance, rec.Instance)
	assert.Equal(t, ServiceName, rec.Service)
	assert.Equal(t, f.home.id, rec.AccountID)
	assert.Equal(t, f.home.id+":user@example.com", rec.UserID)
	assert.Equal(t, "embed", rec.Alias)
	assert.Equal(t, ai.OperationEmbeddings, rec.Operation)
	assert.Equal(t, "openrouter", rec.Provider)
	assert.Equal(t, "mongodb/voyage-4", rec.Model)
	assert.Equal(t, "openrouter", rec.Credential)
	assert.Equal(t, int64(14), rec.Usage.InputTokens)
	assert.Equal(t, int64(123), rec.Usage.CostMicros, "usage.cost is dollars; the record keeps millionths")
	assert.Empty(t, rec.Error)
	assert.Positive(t, rec.Duration)

	f.do(t, f.agent, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": secretQuery, "documents": []string{"a"}}, true)
	rec = f.usage.last(t)
	assert.Equal(t, f.agent.key, rec.UserID, "an agent is keyed by its public key")
	assert.Equal(t, ai.OperationRerank, rec.Operation)
	assert.Equal(t, int64(42), rec.Usage.InputTokens)

	// A refused call leaves a log line and no record.
	n := f.usage.count()
	f.do(t, f.nobody, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, true)
	assert.Equal(t, n, f.usage.count())
	assert.Contains(t, f.logs.all(), "no_grant")

	// The gateway's own store keeps the records for its heartbeat totals.
	recs, err := f.gw.Recorder().Records(context.Background(), time.Time{}, 0)
	require.NoError(t, err)
	assert.Len(t, recs, 2)
	assert.Equal(t, int64(123*2), f.gw.Recorder().Totals().Usage.CostMicros)

	logs := f.logs.all()
	assert.Contains(t, logs, `"alias":"embed"`)
	assert.Contains(t, logs, `"operation":"rerank"`)
	f.noLeak(t)
}

// ---- The platform's own clients ----------------------------------------------

func TestPlatformClientsAgainstTheGateway(t *testing.T) {
	f := newFixture(t)
	endpoint := f.http.URL + "/v1"
	emb, err := rag.NewEmbeddingClient(ai.Credential{
		Name: "gateway", ResourceType: ai.ResourceTypeEmbedding, Provider: ai.ProviderOpenAICompat,
		Endpoint: endpoint, Model: "embed", Bearer: f.user.token,
	}, rag.EmbeddingOptions{Dimensions: 4, DimensionMode: rag.DimensionsExact, InputType: "document", BatchSize: 2})
	require.NoError(t, err)
	vs, err := emb.Embed(context.Background(), []string{"a", "b", "c"})
	require.NoError(t, err)
	require.Len(t, vs, 3)
	assert.Len(t, vs[0], 4)

	rr, err := rank.NewClient(ai.Credential{
		Name: "gateway", ResourceType: ai.ResourceTypeRerank, Provider: ai.ProviderOpenAICompat,
		Endpoint: endpoint, Model: "rerank", Bearer: f.agent.token,
	}, rank.ClientOptions{})
	require.NoError(t, err)
	res, err := rr.Rerank(context.Background(), "q", []string{"a", "b", "c"}, 2)
	require.NoError(t, err)
	require.Len(t, res, 2)
	assert.Equal(t, 2, res[0].Index)

	// The caller's identity decides: the agent may not embed.
	denied, err := rag.NewEmbeddingClient(ai.Credential{
		Name: "gateway", ResourceType: ai.ResourceTypeEmbedding, Provider: ai.ProviderOpenAICompat,
		Endpoint: endpoint, Model: "embed", Bearer: f.agent.token,
	}, rag.EmbeddingOptions{})
	require.NoError(t, err)
	_, err = denied.Embed(context.Background(), []string{"a"})
	var se *rag.EmbeddingStatusError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, http.StatusNotFound, se.Code)
}

// ---- Keys ------------------------------------------------------------------------

func TestCredentialFile(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "openrouter_api_key")
	require.NoError(t, os.WriteFile(keyFile, []byte("sk-from-file\n"), 0o600))
	f := newFixture(t, func(o *Options) {
		u := o.Config.Upstreams["openrouter"]
		u.CredentialFile = keyFile
		o.Config.Upstreams["openrouter"] = u
	})
	key, err := f.vault.Key(context.Background(), "openrouter")
	require.NoError(t, err)
	assert.Equal(t, "sk-from-file", key, "imported at start, trimmed")
	assert.Equal(t, http.StatusOK, f.do(t, f.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, true).status)
	_, auth := f.up.last()
	assert.Equal(t, "Bearer sk-from-file", auth)
	assert.NotContains(t, f.logs.all(), "sk-from-file")

	// A missing file does not fail the start; the upstream answers 503
	// with the reason.
	g := newFixture(t, func(o *Options) {
		u := o.Config.Upstreams["openrouter"]
		u.CredentialFile = filepath.Join(dir, "missing")
		o.Config.Upstreams["openrouter"] = u
		o.Keys = newVault()
	})
	r := g.do(t, g.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, true)
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Equal(t, OutcomeFile, g.usage.last(t).Error)
	assert.Contains(t, g.logs.all(), OutcomeFile)

	// A name taken by another kind of credential is refused, not overwritten.
	clash := newVault()
	clash.types["openrouter"] = ai.ResourceTypeModel
	clash.keys["openrouter"] = "sk-model"
	h := newFixture(t, func(o *Options) {
		u := o.Config.Upstreams["openrouter"]
		u.CredentialFile = keyFile
		o.Config.Upstreams["openrouter"] = u
		o.Keys = clash
	})
	assert.Equal(t, "sk-model", clash.keys["openrouter"])
	r = h.do(t, h.user, "POST", "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, true)
	assert.Equal(t, http.StatusServiceUnavailable, r.status)
	assert.Equal(t, OutcomeKeyType, h.usage.last(t).Error)
}

// ---- Admin views ------------------------------------------------------------------

func TestAdminViews(t *testing.T) {
	f := newFixture(t)
	for _, id := range []identity{f.user, f.agent, f.tenant} {
		assert.Equal(t, http.StatusForbidden, f.do(t, id, "GET", "/api/v1/gateway/upstreams", nil, true).status)
		assert.Equal(t, http.StatusForbidden, f.do(t, id, "PUT", "/api/v1/gateway/grants/x", GrantInput{Aliases: []string{"embed"}}, true).status)
	}

	var ups []UpstreamStatus
	r := f.do(t, f.admin, "GET", "/api/v1/gateway/upstreams", nil, true)
	r.decode(t, &ups)
	require.Len(t, ups, 2)
	// "local" sends no provider policy, so it reports no cost: its alias
	// without prices is unpriced.
	assert.Equal(t, UpstreamStatus{Name: "local", Source: SourceConfig, Kind: KindOpenAICompatible, BaseURL: f.up.URL + "/v1", TimeoutSeconds: 60, Aliases: []string{"embed-local"}, UnpricedAliases: []string{"embed-local"}}, ups[0])
	assert.True(t, ups[1].KeyPresent)
	assert.True(t, ups[1].ProviderPolicy)
	assert.Equal(t, []string{"embed", "embed-free", "rerank"}, ups[1].Aliases)
	assert.NotContains(t, r.body, upstreamKey)

	var aliases []AliasInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/aliases", nil, true).decode(t, &aliases)
	require.Len(t, aliases, 4)
	assert.Equal(t, AliasInfo{Name: "embed", Source: SourceConfig, Type: TypeEmbedding, Upstream: "openrouter", Model: "mongodb/voyage-4", Dimensions: 4,
		InputType: "document", DataCollection: "deny", ZDR: true, Providers: []string{"primeintellect", "deepinfra"}}, aliases[0])

	// Paging follows the admin convention.
	var page ListPage[AliasInfo]
	f.do(t, f.admin, "GET", "/api/v1/gateway/aliases?limit=1&offset=1", nil, true).decode(t, &page)
	assert.Equal(t, 4, page.Total)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "embed-free", page.Items[0].Name)
	assert.Equal(t, http.StatusBadRequest, f.do(t, f.admin, "GET", "/api/v1/gateway/aliases?colour=blue", nil, true).status)

	// Grants: set, list, refuse static and unknown aliases, delete.
	r = f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.nobody.identity, GrantInput{Aliases: []string{"rerank", "embed", "rerank"}}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var g GrantInfo
	r.decode(t, &g)
	assert.Equal(t, []string{"embed", "rerank"}, g.Aliases)
	assert.Equal(t, f.admin.identity, g.UpdatedBy)
	assert.NotEmpty(t, g.UpdatedAt)
	assert.Equal(t, http.StatusOK, f.do(t, f.nobody, "POST", "/v1/rerank", map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}, true).status)

	assert.Equal(t, http.StatusBadRequest, f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/x", GrantInput{Aliases: []string{"nope"}}, true).status)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/"+f.agent.identity, GrantInput{Aliases: []string{"embed"}}, true).status)
	assert.Equal(t, http.StatusConflict, f.do(t, f.admin, "DELETE", "/api/v1/gateway/grants/"+f.agent.identity, nil, true).status)

	var grants []GrantInfo
	f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).decode(t, &grants)
	require.Len(t, grants, 3)
	byID := map[string]GrantInfo{}
	for _, g := range grants {
		byID[g.Identity] = g
	}
	assert.True(t, byID[f.agent.identity].Static)
	assert.False(t, byID[f.user.identity].Static)

	var del GrantDeleted
	f.do(t, f.admin, "DELETE", "/api/v1/gateway/grants/"+f.nobody.identity, nil, true).decode(t, &del)
	assert.True(t, del.Deleted)
	f.do(t, f.admin, "DELETE", "/api/v1/gateway/grants/"+f.nobody.identity, nil, true).decode(t, &del)
	assert.False(t, del.Deleted)
	assert.Equal(t, http.StatusForbidden, f.do(t, f.nobody, "GET", "/v1/models", nil, true).status)

	// The contract is served.
	resp, err := http.Get(f.http.URL + "/api/v1/openapi.json")
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Contains(t, string(raw), "/api/v1/gateway/grants/{identity}")
	assert.Contains(t, string(raw), "/v1/embeddings")
}

func TestNewServerRefusesABadConfig(t *testing.T) {
	keyPEM, certPEM := testCert(t)
	_, err := NewServer(Options{
		Server:    &server.ServerOptions{Application: "unit_testing", Component: ServiceName, PrivateKey: keyPEM, Certificate: certPEM},
		Config:    Config{Aliases: map[string]Alias{"embed": {Type: TypeEmbedding, Upstream: "none", Model: "m"}}},
		StorePath: filepath.Join(t.TempDir(), "gw.db"),
	})
	require.Error(t, err)
	_, err = NewServer(Options{Server: &server.ServerOptions{}})
	require.Error(t, err)
}
