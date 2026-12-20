package gateway

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTopLevelKeys(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{`{}`, nil},
		{` { "a" : 1 , "b":[{"model":"x"},"}{"],"c":{"model":{"d":"\""}} } `, []string{"a", "b", "c"}},
		{`{"model":"a","Model":"b","model":"c"}`, []string{"model", "Model", "model"}},
		{`{"model":"a","x\\":"\"model\""}`, []string{"model", `x\`}},
		{`{"messages":[{"content":"},{\"model\":1"}],"model":"m"}`, []string{"messages", "model"}},
	} {
		got, ok := topLevelKeys([]byte(c.raw))
		require.True(t, ok, c.raw)
		assert.Equal(t, c.want, got, c.raw)
	}
	for _, bad := range []string{`[1]`, `{"a":"`} {
		_, ok := topLevelKeys([]byte(bad))
		assert.False(t, ok, bad)
	}
	assert.False(t, namesModelTwice([]string{"model", "messages", "models"}))
	assert.True(t, namesModelTwice([]string{"model", "model"}))
	assert.True(t, namesModelTwice([]string{"Model", "model"}))
	assert.True(t, namesModelTwice([]string{"MODEL"}))
}

// A body that names its model more than once is answered 400 before the
// alias is looked at, on messages, count_tokens and chat; nothing goes
// upstream.
func TestASecondModelKeyIsRefused(t *testing.T) {
	f, ant, or := passFixture(t)
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"smart", "fast-cheap"}}))
	rest := `,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	for _, c := range []struct{ route, body string }{
		{"/v1/messages", `{"model":"claude-opus-5-5","Model":"smart"` + rest},
		{"/v1/messages", `{"model":"claude-opus-5-5","model":"smart"` + rest},
		{"/v1/messages", `{"Model":"smart","model":"smart"` + rest},
		{"/v1/messages/count_tokens", `{"model":"claude-opus-5-5","Model":"smart"` + rest},
		{"/v1/messages/count_tokens", `{"model":"claude-opus-5-5","model":"smart"` + rest},
		{"/api/v1/messages", `{"MODEL":"smart"` + rest},
		{"/v1/chat/completions", `{"Model":"vendor/expensive","model":"fast-cheap","messages":[]}`},
		{"/v1/chat/completions", `{"model":"fast-cheap","Model":"vendor/expensive","messages":[]}`},
		{"/v1/chat/completions", `{"model":"fast-cheap","model":"fast-cheap","messages":[]}`},
	} {
		resp, body := f.post(t, f.user, c.route, c.body, nil)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s %s", c.route, c.body)
		assert.Contains(t, body, "names its model more than once", c.route)
	}
	assert.Zero(t, ant.count())
	assert.Zero(t, or.count())
}

// On a chat alias whose upstream (or fallback's) sends the provider
// policy, models and route are refused like provider; an upstream that
// sends none passes them on.
func TestRoutingKeysAreRefusedWithAPolicy(t *testing.T) {
	f, _, or := passFixture(t)
	plain := newPassStub(t)
	answer := func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}
	plain.set(answer)
	or.set(answer)
	f.gw.catalog().upstreams["plain"] = newUpstream("plain", Upstream{Kind: KindOpenAICompatible, BaseURL: plain.URL + "/v1", ProviderPolicy: new(false), Timeout: 2 * time.Second}, nil, nil, nil)
	f.gw.catalog().cfg.Aliases["plain-chat"] = Alias{Type: TypeChat, Upstream: "plain", Model: "local"}
	f.gw.catalog().cfg.Aliases["plain-then-policy"] = Alias{Type: TypeChat, Upstream: "plain", Model: "local", Fallback: "fast-cheap"}

	for _, extra := range []string{`"models":["vendor/expensive"]`, `"route":"fallback"`, `"Models":[]`} {
		for _, alias := range []string{"fast-cheap", "plain-then-policy"} {
			resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"`+alias+`",`+extra+`,"messages":[]}`, nil)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s %s", alias, extra)
			assert.Contains(t, body, "models and route")
		}
		resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"plain-chat",`+extra+`,"messages":[]}`, nil)
		assert.Equal(t, http.StatusOK, resp.StatusCode, body)
	}
	assert.Zero(t, or.count())
	assert.Equal(t, 3, plain.count())
}

// A body that names its model once still goes upstream byte for byte
// when the alias is named after its model.
func TestOneModelKeyPassesUnchanged(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	body := `{"model":"claude-opus-5-5","max_tokens":64,"metadata":{"model":"x"},"messages":[{"role":"user","content":"{\"Model\":1}"}]}`
	resp, out := f.post(t, f.admin, "/v1/messages", body, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)
	assert.Equal(t, body, string(ant.call(0).body))
}
