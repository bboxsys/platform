package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Whom the calls of these tests say they are made for.
const (
	claimedAccount = "claimed-account-0001"
	claimedUser    = "claimed-user-0002"
	claimedSession = "claimed-session-0003"
)

// claim is the three headers a client that calls for its own users sends.
func claim() map[string]string {
	return map[string]string{
		ai.HeaderGatewayAccount: claimedAccount,
		ai.HeaderGatewayUser:    claimedUser,
		ai.HeaderGatewaySession: claimedSession,
	}
}

// plainUpstreams answers a whole body on both upstreams, in each one's
// dialect; remoteUpstreams is the streamed form.
func plainUpstreams(ant, chat *passStub) {
	body := func(s string) func(http.ResponseWriter, *http.Request, int) {
		return func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, s)
		}
	}
	ant.set(body(`{"id":"msg_1","type":"message","content":[],"usage":{"input_tokens":25,"output_tokens":5}}`))
	chat.set(body(`{"id":"c1","choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6}}`))
}

const chatBody = `{"model":"fast-cheap","messages":[{"role":"user","content":"hello"}]}`

func streamed(body string) string {
	if strings.Contains(body, `"stream":false`) {
		return strings.Replace(body, `"stream":false`, `"stream":true`, 1)
	}
	return strings.Replace(body, `{`, `{"stream":true,`, 1)
}

// all returns a copy of the records captured.
func (u *usageCapture) all() []usage.Record {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]usage.Record(nil), u.records...)
}

// The account, the user and the session a key holder names are on the
// record of its call, on the two model routes, streamed and not; the
// identity and the account charged stay the key's.
func TestOnBehalfIsRecorded(t *testing.T) {
	f, ant, chat := passFixture(t)
	id := remoteIdentity(t, f, "claude-opus-5-5", "fast-cheap")
	key := asKey(f.createKey(t, id, "assistant", 0).Key)
	n := 0
	for _, tc := range []struct {
		name, path, body string
		upstreams        func(ant, chat *passStub)
	}{
		{"messages", "/v1/messages", messagesBody, plainUpstreams},
		{"messages streamed", "/v1/messages", streamed(messagesBody), remoteUpstreams},
		{"chat", "/v1/chat/completions", chatBody, plainUpstreams},
		{"chat streamed", "/v1/chat/completions", streamed(chatBody), remoteUpstreams},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.upstreams(ant, chat)
			resp, out := f.post(t, key, tc.path, tc.body, claim())
			require.Equal(t, http.StatusOK, resp.StatusCode, out)
			n++
			f.waitUsage(t, n)
			rec := f.usage.last(t)
			assert.Equal(t, claimedAccount, rec.OnBehalfAccount)
			assert.Equal(t, claimedUser, rec.OnBehalfUser)
			assert.Equal(t, claimedSession, rec.SessionID)
			assert.Equal(t, id.identity, rec.UserID)
			assert.Equal(t, f.home.id, rec.AccountID)
			assert.Empty(t, rec.Error)
		})
	}
}

// Embeddings and rerank calls leave a record too, so it says the same.
func TestOnBehalfIsRecordedOnEmbeddingsAndRerank(t *testing.T) {
	f := newFixture(t)
	for i, tc := range []struct{ path, body string }{
		{"/v1/embeddings", `{"model":"embed","input":"one"}`},
		{"/v1/rerank", `{"model":"rerank","query":"q","documents":["a","b"]}`},
	} {
		resp, out := f.post(t, f.admin, tc.path, tc.body, claim())
		require.Equal(t, http.StatusOK, resp.StatusCode, out)
		f.waitUsage(t, i+1)
		rec := f.usage.last(t)
		assert.Equal(t, []string{claimedAccount, claimedUser, claimedSession},
			[]string{rec.OnBehalfAccount, rec.OnBehalfUser, rec.SessionID}, tc.path)
	}
}

// A value a well-behaved client would not send counts as none: it is
// neither cut nor cleaned, and the call goes on.
func TestOnBehalfDropsInvalidValues(t *testing.T) {
	f, ant, chat := passFixture(t)
	plainUpstreams(ant, chat)
	longest := strings.Repeat("a", ai.MaxGatewayCallerValue)
	for i, tc := range []struct{ name, value, want string }{
		{"at the bound", longest, longest},
		{"at the bound with blanks around it", "  " + longest + " ", longest},
		{"over the bound", longest + "a", ""},
		{"not ASCII", "us\u00e9r", ""},
		{"a control character", "us\ter", ""},
		{"blank", "   ", ""},
		{"blanks inside", "two words", "two words"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, out := f.post(t, f.admin, "/v1/messages", messagesBody, map[string]string{
				ai.HeaderGatewayAccount: tc.value, ai.HeaderGatewayUser: tc.value, ai.HeaderGatewaySession: tc.value,
			})
			require.Equal(t, http.StatusOK, resp.StatusCode, out)
			f.waitUsage(t, i+1)
			rec := f.usage.last(t)
			assert.Equal(t, tc.want, rec.OnBehalfAccount)
			assert.Equal(t, tc.want, rec.OnBehalfUser)
			assert.Equal(t, tc.want, rec.SessionID)
		})
	}
}

// Claude Code's own session header wins over the gateway's, which fills
// the session only without it.
func TestOnBehalfSessionYieldsToClaudeCodes(t *testing.T) {
	f, ant, chat := passFixture(t)
	plainUpstreams(ant, chat)
	n := 0
	for _, route := range []struct{ path, body string }{{"/v1/messages", messagesBody}, {"/v1/chat/completions", chatBody}} {
		for _, tc := range []struct{ claude, want string }{
			{"claude-session", "claude-session"},
			{"  ", claimedSession},
			{"", claimedSession},
		} {
			hdr := claim()
			if tc.claude != "" {
				hdr["X-Claude-Code-Session-Id"] = tc.claude
			}
			resp, out := f.post(t, f.admin, route.path, route.body, hdr)
			require.Equal(t, http.StatusOK, resp.StatusCode, out)
			n++
			f.waitUsage(t, n)
			rec := f.usage.last(t)
			assert.Equal(t, tc.want, rec.SessionID, "%s, Claude Code's %q", route.path, tc.claude)
			assert.Equal(t, claimedUser, rec.OnBehalfUser)
		}
	}
}

// assertNoClaim fails when an upstream request carries an X-Gateway-*
// header, or a claimed value anywhere.
func assertNoClaim(t *testing.T, what string, hdr http.Header, body []byte) {
	t.Helper()
	require.NotEmpty(t, hdr, what)
	for k := range hdr {
		assert.False(t, strings.HasPrefix(strings.ToLower(k), "x-gateway-"), "%s: %s reached the upstream", what, k)
	}
	all := mustJSON(hdr) + string(body)
	for _, v := range []string{claimedAccount, claimedUser, claimedSession} {
		assert.NotContains(t, all, v, what)
	}
}

// No provider is told whom a call is made for, whatever its kind: the
// header that names the caller stops at the gateway.
func TestOnBehalfNeverReachesAnUpstream(t *testing.T) {
	call := func(t *testing.T, f *fixture, path, body string) {
		t.Helper()
		resp, out := f.post(t, f.admin, path, body, claim())
		require.Equal(t, http.StatusOK, resp.StatusCode, out)
	}

	t.Run("anthropic and openai_compatible", func(t *testing.T) {
		f, ant, chat := passFixture(t, func(o *Options) {
			o.Config.Aliases["pass-embed"] = Alias{Type: TypeEmbedding, Upstream: "chat", Model: "m"}
			o.Config.Aliases["pass-rerank"] = Alias{Type: TypeRerank, Upstream: "chat", Model: "m"}
		})
		plainUpstreams(ant, chat)
		call(t, f, "/v1/messages?beta=true", messagesBody)
		call(t, f, "/v1/messages/count_tokens", messagesBody)
		call(t, f, "/v1/chat/completions", chatBody)
		remoteUpstreams(ant, chat)
		call(t, f, "/v1/messages", streamed(messagesBody))
		call(t, f, "/v1/chat/completions", streamed(chatBody))
		// The first upstream is overloaded: its fallback is not told either.
		ant.set(func(w http.ResponseWriter, r *http.Request, _ int) {
			if !strings.HasPrefix(r.URL.Path, "/b/") {
				w.WriteHeader(529)
				return
			}
			_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1,"output_tokens":1}}`)
		})
		call(t, f, "/v1/messages", messagesBody)
		chat.set(func(w http.ResponseWriter, r *http.Request, _ int) {
			if strings.HasSuffix(r.URL.Path, "/rerank") {
				_, _ = io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.5}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1]}]}`)
		})
		call(t, f, "/v1/embeddings", `{"model":"pass-embed","input":"one"}`)
		call(t, f, "/v1/rerank", `{"model":"pass-rerank","query":"q","documents":["a"]}`)
		require.Equal(t, 5, ant.count())
		require.Equal(t, 4, chat.count())
		for _, p := range []*passStub{ant, chat} {
			for i := range p.count() {
				assertNoClaim(t, p.call(i).path, p.call(i).header, p.call(i).body)
			}
		}
	})

	t.Run("bedrock", func(t *testing.T) {
		for auth, credential := range map[string]string{
			"key":   bedrockAPIKey,
			"sigv4": mustJSON(map[string]string{"access_key_id": awsAccessKeyID, "secret_access_key": awsSecretKey}),
		} {
			stub := newCloudStub(t)
			stub.setAuth(auth)
			stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke", answer(t, "bedrock/messages.response.json", nil))
			stub.on("/openai/v1/chat/completions", answer(t, "bedrock/chat.response.json", nil))
			f := cloudFixture(t, stub)
			f.vault.set("bedrock", credential)
			call(t, f, "/v1/messages", messagesFor("claude-bedrock", false))
			call(t, f, "/v1/chat/completions", `{"model":"gpt-bedrock","messages":[]}`)
			require.Equal(t, 2, stub.count())
			for i := range 2 {
				assertNoClaim(t, "bedrock "+auth, stub.call(i).header, stub.call(i).body)
			}
		}
	})

	t.Run("vertex", func(t *testing.T) {
		stub := newCloudStub(t)
		stub.on(vertexBase+"/publishers/anthropic/models/claude-opus-5-5@20261101:streamRawPredict", func(w http.ResponseWriter, _ cloudReq) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(readTestdata(t, "vertex/messages-stream.sse"))
		})
		stub.on(vertexBase+"/endpoints/openapi/chat/completions", answer(t, "vertex/chat.response.json", nil))
		stub.on(vertexBase+"/publishers/google/models/text-embedding-005:predict", answer(t, "vertex/embed.response.json", nil))
		f := cloudFixture(t, stub)
		f.vault.set("vertex", stub.serviceAccountJSON(t))
		call(t, f, "/v1/messages", messagesFor("claude-vertex", true))
		call(t, f, "/v1/chat/completions", `{"model":"gemini-chat","messages":[]}`)
		call(t, f, "/v1/embeddings", `{"model":"gecko-embed","input":["one","two"]}`)
		require.Equal(t, 3, stub.count())
		for i := range 3 {
			assertNoClaim(t, "vertex", stub.call(i).header, stub.call(i).body)
		}
	})

	t.Run("nats", func(t *testing.T) {
		f, llm, _ := natsFixture(t, true)
		call(t, f, "/v1/chat/completions", `{"model":"local-chat","messages":[]}`)
		assertNoClaim(t, "nats chat", llm.last().header, llm.last().body)
		call(t, f, "/v1/embeddings", `{"model":"local-embed","input":"one"}`)
		assertNoClaim(t, "nats embeddings", llm.last().header, llm.last().body)
	})
}

// What a key holder claims decides nothing: a call that names another
// account and an administrator is authenticated, granted, charged and
// budgeted as the same call without the headers.
func TestOnBehalfGrantsAndChargesNothing(t *testing.T) {
	const million = `{"id":"msg_1","usage":{"input_tokens":1000000,"output_tokens":0}}`
	// run makes the same calls on a gateway of its own, with and without
	// the claim, and answers what each came to.
	type outcome struct {
		statuses []int
		record   ai.RunRecord
		spent    bool
		calls    int
	}
	run := func(t *testing.T, claiming bool) outcome {
		f, ant, _ := passFixture(t, withBudget("5", "100"))
		ant.set(func(w http.ResponseWriter, _ *http.Request, _ int) { _, _ = io.WriteString(w, million) })
		id := remoteIdentity(t, f, "claude-opus-5-5")
		key := asKey(f.createKey(t, id, "assistant", 0).Key)
		var hdr map[string]string
		if claiming {
			hdr = map[string]string{ai.HeaderGatewayAccount: f.tenant.account, ai.HeaderGatewayUser: f.admin.identity}
		}
		var o outcome
		post := func(id identity, body string) {
			resp, _ := f.post(t, id, "/v1/messages", body, hdr)
			o.statuses = append(o.statuses, resp.StatusCode)
		}
		post(identity{}, messagesBody)                 // no credential
		post(asKey(KeyPrefix+"unknown"), messagesBody) // a bad one
		post(f.nobody, messagesBody)                   // no grant
		post(key, messagesFor("smart", false))         // not in the grant, though in the administrator's
		post(key, messagesBody)                        // $4
		f.waitUsage(t, 1)
		post(key, messagesBody) // $8, over the $5 of the day
		f.waitUsage(t, 2)
		post(key, messagesBody) // refused

		recs := f.usage.all()
		require.Len(t, recs, 2)
		for _, r := range recs {
			assert.Equal(t, id.identity, r.UserID, "the key's identity is charged")
			assert.Equal(t, f.home.id, r.AccountID, "in the key's account")
			assert.EqualValues(t, 4_000_000, r.Usage.CostMicros)
		}
		if claiming {
			assert.Equal(t, f.tenant.account, recs[0].OnBehalfAccount)
			assert.Equal(t, f.admin.identity, recs[0].OnBehalfUser)
		} else {
			assert.Empty(t, recs[0].OnBehalfAccount+recs[0].OnBehalfUser)
		}
		o.spent, _, _ = f.gw.budgetCheck(Caller{Identity: id.identity, Account: f.home.id})
		over, _, _ := f.gw.budgetCheck(Caller{Identity: f.admin.identity, Account: f.home.id})
		assert.False(t, over, "the identity named is charged nothing")
		o.record, o.calls = recs[0].RunRecord, ant.count()
		return o
	}
	with, without := run(t, true), run(t, false)
	assert.Equal(t, without.statuses, with.statuses)
	assert.Equal(t, []int{401, 401, 403, 404, 200, 200, 429}, with.statuses)
	assert.Equal(t, without.calls, with.calls)
	assert.True(t, with.spent && without.spent)
	assert.Equal(t, without.record.Usage, with.record.Usage)
	assert.Equal(t, without.record.Alias, with.record.Alias)
}

// The call's log line says whom it was made for, on count_tokens as well,
// which leaves no record; a call that names no one has no such field.
func TestOnBehalfInTheLogLine(t *testing.T) {
	f, ant, chat := passFixture(t)
	plainUpstreams(ant, chat)
	line := func(operation string) map[string]any {
		f.waitLog(t, `"operation":"`+operation+`"`)
		for l := range strings.SplitSeq(f.logs.all(), "\n") {
			var m struct {
				Fields map[string]any `json:"fields"`
			}
			if json.Unmarshal([]byte(l), &m) == nil && m.Fields["operation"] == operation {
				return m.Fields
			}
		}
		t.Fatal("no log line of " + operation)
		return nil
	}
	f.post(t, f.admin, "/v1/messages", messagesBody, claim())
	f.post(t, f.admin, "/v1/messages/count_tokens", messagesBody, claim())
	for _, op := range []string{ai.OperationMessages, ai.OperationCountTokens} {
		m := line(op)
		assert.Equal(t, claimedAccount, m["onBehalfAccount"], op)
		assert.Equal(t, claimedUser, m["onBehalfUser"], op)
		assert.Equal(t, claimedSession, m["session"], op)
		assert.Equal(t, f.admin.identity, m["identity"], op)
	}
	f.post(t, f.admin, "/v1/chat/completions", chatBody, nil)
	m := line(ai.OperationChat)
	for _, k := range []string{"onBehalfAccount", "onBehalfUser", "session"} {
		assert.NotContains(t, m, k)
	}
	f.waitUsage(t, 2)
	assert.Equal(t, 2, f.usage.count(), "count_tokens leaves no record")
}
