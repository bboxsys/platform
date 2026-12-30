package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/anthropic"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/ai/openai"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests hold what an assistant of another deployment rests on: a
// gateway key is all it has (no platform token, no account header), and
// with it alone it lists the aliases it may call and runs turns on them.

// remoteIdentity is a machine identity of the gateway's account, as an
// administrator makes one for another product, granted aliases through the
// grant route.
func remoteIdentity(t *testing.T, f *fixture, aliases ...string) identity {
	t.Helper()
	id := mint(t, f.ids, f.home, "other-product@example.com", true)
	remoteGrant(t, f, id, aliases...)
	return id
}

func remoteGrant(t *testing.T, f *fixture, id identity, aliases ...string) {
	t.Helper()
	r := f.do(t, f.admin, http.MethodPut, "/api/v1/gateway/grants/"+id.identity, GrantInput{Aliases: aliases}, true)
	require.Equal(t, http.StatusOK, r.status, r.body)
}

func remoteRevoke(t *testing.T, f *fixture, k KeyCreated) {
	t.Helper()
	var del KeyDeleted
	f.do(t, f.admin, http.MethodDelete, "/api/v1/gateway/keys/"+k.ID, nil, true).decode(t, &del)
	require.True(t, del.Deleted)
}

// remoteUpstreams answers a streamed text on both upstreams, in each
// one's dialect.
func remoteUpstreams(ant, chat *passStub) {
	stream := func(w http.ResponseWriter, lines ...string) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, l := range lines {
			_, _ = io.WriteString(w, l+"\n\n")
		}
	}
	ant.set(func(w http.ResponseWriter, _ *http.Request, _ int) {
		stream(w,
			"event: message_start\ndata: "+`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1}}}`,
			"event: content_block_start\ndata: "+`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			"event: content_block_delta\ndata: "+`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"from messages"}}`,
			"event: content_block_stop\ndata: "+`{"type":"content_block_stop","index":0}`,
			"event: message_delta\ndata: "+`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
			"event: message_stop\ndata: "+`{"type":"message_stop"}`,
		)
	})
	chat.set(func(w http.ResponseWriter, _ *http.Request, _ int) {
		stream(w,
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"from chat"},"finish_reason":"stop"}]}`,
			`data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6}}`,
			`data: [DONE]`,
		)
	})
}

// noKeyIn fails when a key's secret, with or without its prefix, or its
// hash is in any of texts.
func noKeyIn(t *testing.T, k KeyCreated, texts ...string) {
	t.Helper()
	everything := strings.Join(texts, "\n")
	// Contains, not NotContains, so a failure does not print the texts.
	assert.False(t, strings.Contains(everything, strings.TrimPrefix(k.Key, KeyPrefix)), "a gateway key's secret leaked")
	assert.False(t, strings.Contains(everything, keyHash(k.Key)), "a gateway key's hash leaked")
}

// A key authenticates on the three routes an assistant uses, as a bearer
// and in x-api-key, with no account header; the listing is the grant with
// the types; and a revoked or expired key is refused on all three with
// the key in no answer and no log line.
func TestRemoteKeyOnTheAssistantsRoutes(t *testing.T) {
	f, ant, chat := passFixture(t)
	remoteUpstreams(ant, chat)
	id := remoteIdentity(t, f, "smart", "fast-cheap", "embed")

	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/models", ""},
		{http.MethodPost, "/v1/messages", `{"model":"smart","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`},
		{http.MethodPost, "/v1/chat/completions", `{"model":"fast-cheap","stream":true,"messages":[{"role":"user","content":"hello"}]}`},
	}
	schemes := map[string]func(http.Header, string){
		"bearer":    func(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) },
		"x-api-key": func(h http.Header, key string) { h.Set("x-api-key", key) },
	}
	send := func(k KeyCreated, scheme string, i int) (int, string) {
		req, err := http.NewRequest(routes[i].method, f.http.URL+routes[i].path, strings.NewReader(routes[i].body))
		require.NoError(t, err)
		schemes[scheme](req.Header, k.Key)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, mustJSON(resp.Header) + string(raw)
	}

	revoked := f.createKey(t, id, "revoked", 0)
	expired := f.createKey(t, id, "expired", 1)
	assert.Equal(t, id.identity, revoked.Identity)

	for scheme := range schemes {
		for i, rt := range routes {
			status, out := send(revoked, scheme, i)
			assert.Equal(t, http.StatusOK, status, "%s %s: %s", scheme, rt.path, out)
			noKeyIn(t, revoked, out)
		}
	}

	r := f.do(t, asKey(revoked.Key), http.MethodGet, "/v1/models", nil, false)
	var list ModelList
	r.decode(t, &list)
	types := map[string]string{}
	for _, m := range list.Data {
		types[m.ID] = m.Type
	}
	assert.Equal(t, map[string]string{"smart": TypeMessages, "fast-cheap": TypeChat, "embed": TypeEmbedding}, types)
	assert.Len(t, list.Data, 3)

	// An alias outside the grant answers as a missing one.
	resp, out := f.post(t, identity{}, "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64,"messages":[]}`,
		map[string]string{"Authorization": "Bearer " + revoked.Key})
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, out)

	remoteRevoke(t, f, revoked)
	var rec keyRecord
	require.NoError(t, f.gw.st.GetOne(keyPrefix+keyHash(expired.Key), &rec))
	past := time.Now().Add(-time.Second)
	rec.ExpiresAt = &past
	require.NoError(t, f.gw.st.PutOne(keyPrefix+keyHash(expired.Key), rec))

	calls := ant.count() + chat.count()
	for _, k := range []KeyCreated{revoked, expired} {
		for scheme := range schemes {
			for i, rt := range routes {
				status, out := send(k, scheme, i)
				assert.Equal(t, http.StatusUnauthorized, status, "%s key, %s %s", k.Name, scheme, rt.path)
				noKeyIn(t, k, out)
			}
		}
		noKeyIn(t, k, f.logs.all())
	}
	assert.Equal(t, calls, ant.count()+chat.count(), "a refused key reaches no upstream")
	f.waitLog(t, "gateway: call") // the log capture is live
}

// remoteProvider builds the provider of one offered alias as the
// unexported ModelGateway.factory of ai/instance does: the anthropic
// provider for a messages alias, the openai one for a chat alias, both in
// gateway mode with the ModelGateway's own URL, Token and HTTPClient.
func remoteProvider(t *testing.T, mg *instance.ModelGateway, a instance.GatewayAlias) ai.Provider {
	t.Helper()
	cred := ai.Credential{Name: a.Name, ResourceType: ai.ResourceTypeModel, Provider: ai.ProviderGateway, Endpoint: mg.URL, Model: a.Name}
	var p ai.Provider
	var err error
	if a.Type == instance.GatewayChat {
		p, err = openai.New(cred, openai.Options{HTTPClient: mg.HTTPClient, GatewayToken: mg.Token})
	} else {
		p, err = anthropic.New(cred, anthropic.Options{Fallbacks: true, CacheConversation: true, HTTPClient: mg.HTTPClient, GatewayToken: mg.Token})
	}
	require.NoError(t, err)
	return p
}

// An instance.RemoteGateway with a key file against this gateway: the
// aliases arrive with their types, a messages and a chat alias each answer
// a turn recorded under the key's identity, a later grant is offered after
// a refresh, and a revoked key fails the next turn without the key in the
// error, the state or a log line.
func TestRemoteGatewayEndToEnd(t *testing.T) {
	f, ant, chat := passFixture(t)
	remoteUpstreams(ant, chat)
	id := remoteIdentity(t, f, "smart", "fast-cheap", "embed", "rerank")
	k := f.createKey(t, id, "other product", 0)

	keyFile := filepath.Join(t.TempDir(), "gateway-key")
	require.NoError(t, os.WriteFile(keyFile, []byte(k.Key+"\n"), 0o600))
	clientLogs := &logCapture{}
	rg, err := instance.NewRemoteGateway(instance.RemoteGatewayOptions{
		URL:     f.http.URL + "/v1",
		KeyFile: keyFile,
		Refresh: 50 * time.Millisecond,
		Logger:  logger.NewLogger("unit_testing", "ai").AttachPublisher(clientLogs, "ai", 1_000_000),
	})
	require.NoError(t, err)
	t.Cleanup(rg.Close)

	chatAlias := instance.GatewayAlias{Name: "fast-cheap", Type: instance.GatewayChat}
	messagesAlias := instance.GatewayAlias{Name: "smart", Type: instance.GatewayMessages}
	require.Equal(t, []instance.GatewayAlias{chatAlias, messagesAlias}, rg.Aliases(),
		"read before NewRemoteGateway returns; the embedding and rerank aliases are left out")
	st := rg.State()
	assert.Equal(t, 2, st.Aliases)
	assert.Empty(t, st.Error)

	mg := rg.ModelGateway()
	require.NotNil(t, mg.More)
	assert.Equal(t, rg.Aliases(), mg.More())

	tool := ai.NewTool("get_thing", "Fetch a thing by id.", json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`), true, nil)
	turn := func(a instance.GatewayAlias) (*ai.Turn, error) {
		p := remoteProvider(t, mg, a)
		return p.Turn(context.Background(), ai.TurnInput{
			System: "be brief", Messages: []ai.Message{p.UserMessage("hello")}, Tools: []ai.Tool{tool},
		}, nil)
	}
	for i, tc := range []struct {
		alias         instance.GatewayAlias
		text          string
		operation     string
		input, output int64
		up            *passStub
	}{
		{messagesAlias, "from messages", ai.OperationMessages, 25, 5, ant},
		{chatAlias, "from chat", ai.OperationChat, 40, 6, chat},
	} {
		got, err := turn(tc.alias)
		require.NoError(t, err, tc.alias.Name)
		assert.Equal(t, tc.text, got.Text)
		assert.Equal(t, tc.input, got.Usage.InputTokens)
		assert.Equal(t, tc.output, got.Usage.OutputTokens)

		f.waitUsage(t, i+1)
		rec := f.usage.last(t)
		assert.Equal(t, id.identity, rec.UserID, "the usage is the key's identity's")
		assert.Equal(t, f.home.id, rec.AccountID)
		assert.Equal(t, tc.alias.Name, rec.Alias)
		assert.Equal(t, tc.operation, rec.Operation)
		assert.Empty(t, rec.Error)

		require.Equal(t, 1, tc.up.count())
		seen := tc.up.call(0)
		noKeyIn(t, k, mustJSON(seen.header), seen.query, string(seen.body))
	}

	// A grant made after the start is offered after a refresh.
	remoteGrant(t, f, id, "smart", "fast-cheap", "embed", "rerank", "opus-b")
	added := instance.GatewayAlias{Name: "opus-b", Type: instance.GatewayMessages}
	require.Eventually(t, func() bool { return len(rg.Aliases()) == 3 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []instance.GatewayAlias{chatAlias, added, messagesAlias}, rg.Aliases())
	got, err := turn(added)
	require.NoError(t, err)
	assert.Equal(t, "from messages", got.Text)

	// Revoked: the next turn fails, and the refresh says so and keeps the
	// aliases last read.
	remoteRevoke(t, f, k)
	calls := ant.count() + chat.count()
	for _, a := range []instance.GatewayAlias{messagesAlias, chatAlias} {
		_, err := turn(a)
		require.Error(t, err, a.Name)
		assert.Equal(t, http.StatusUnauthorized, ai.ErrorStatus(err), a.Name)
		noKeyIn(t, k, err.Error())
	}
	assert.Equal(t, calls, ant.count()+chat.count())
	require.Eventually(t, func() bool { return rg.State().Error != "" }, 5*time.Second, 10*time.Millisecond)
	assert.Len(t, rg.Aliases(), 3)
	// The client sets its state first and logs then.
	require.Eventually(t, func() bool { return clientLogs.all() != "" }, 5*time.Second, 10*time.Millisecond, "the client logs that the gateway stopped answering")
	noKeyIn(t, k, mustJSON(rg.State()), clientLogs.all(), f.logs.all())

	// A new key in the same file is used without a restart.
	k2 := f.createKey(t, id, "rotated", 0)
	require.NoError(t, os.WriteFile(keyFile, []byte(k2.Key), 0o600))
	require.Eventually(t, func() bool { return rg.State().Error == "" }, 5*time.Second, 10*time.Millisecond)
	got, err = turn(messagesAlias)
	require.NoError(t, err)
	assert.Equal(t, "from messages", got.Text)
	noKeyIn(t, k2, mustJSON(rg.State()), clientLogs.all(), f.logs.all())
	f.noLeak(t)
}
