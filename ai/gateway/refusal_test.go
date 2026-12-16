package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefusalFacts(t *testing.T) {
	cases := []struct {
		name, body, typ, field string
	}{
		{"anthropic", `{"type":"error","error":{"type":"invalid_request_error","message":"context_management: Extra inputs are not permitted"}}`, "invalid_request_error", "context_management"},
		{"a path", `{"type":"error","error":{"type":"invalid_request_error","message":"messages.0.content.1: the quoted words: secret"}}`, "invalid_request_error", "messages.0.content.1"},
		{"prose before the colon", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens"}}`, "invalid_request_error", ""},
		{"no colon", `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens."}}`, "invalid_request_error", ""},
		{"openai code alone", `{"error":{"code":"model_not_found","message":"The model does not exist"}}`, "model_not_found", ""},
		{"google", `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Request contains an invalid argument."}}`, "INVALID_ARGUMENT", ""},
		{"a type that is text", `{"error":{"type":"this is a sentence","message":"x"}}`, "", ""},
		{"an error that is a string", `{"error":"bad request"}`, "", ""},
		{"not JSON", `<html>Bad Request</html>`, "", ""},
		{"empty", ``, "", ""},
	}
	for _, c := range cases {
		typ, field := refusalFacts([]byte(c.body))
		assert.Equal(t, c.typ, typ, c.name)
		assert.Equal(t, c.field, field, c.name)
	}
	long := `{"error":{"type":"t","message":"` + strings.Repeat("a", maxRefusalField+1) + `: x"}}`
	_, field := refusalFacts([]byte(long))
	assert.Empty(t, field, "a field past the bound is not named")
}

// An upstream's refusal is a warning naming its type and field, never its
// message; an upstream's rate limit stays at info.
func TestAnUpstreamRefusalIsAWarning(t *testing.T) {
	const quoted = "Extra inputs are not permitted"
	stub := newCloudStub(t)
	stub.setAuth("key")
	path := vertexBase + "/publishers/anthropic/models/claude-opus-5-5@20261101:rawPredict"
	f := cloudFixture(t, stub)
	f.vault.set("vertex", stub.serviceAccountJSON(t))

	callLine := func(t *testing.T, n int) map[string]any {
		t.Helper()
		var lines []map[string]any
		require.Eventually(t, func() bool {
			lines = lines[:0]
			for _, l := range strings.Split(f.logs.all(), "\n") {
				var e logentry.LogEntry
				if json.Unmarshal([]byte(l), &e) == nil && e.Message == "gateway: call" && e.Fields["alias"] == "claude-vertex" {
					m := map[string]any{"level": e.Level}
					for k, v := range e.Fields {
						m[k] = v
					}
					lines = append(lines, m)
				}
			}
			return len(lines) >= n
		}, 5*time.Second, 10*time.Millisecond)
		return lines[n-1]
	}
	body := `{"model":"claude-vertex","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`

	stub.on(path, func(w http.ResponseWriter, _ cloudReq) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"context_management: ` + quoted + `"}}`))
	})
	resp, out := f.post(t, f.admin, "/v1/messages", body, nil)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, out)
	assert.Contains(t, out, quoted, "the caller still gets the upstream's message")
	line := callLine(t, 1)
	assert.Equal(t, "warn", line["level"])
	assert.Equal(t, "invalid_request_error", line["errorType"])
	assert.Equal(t, "context_management", line["errorField"])
	assert.NotContains(t, f.logs.all(), quoted, "the message is never logged")

	stub.on(path, func(w http.ResponseWriter, _ cloudReq) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`))
	})
	resp, out = f.post(t, f.admin, "/v1/messages", body, nil)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode, out)
	line = callLine(t, 2)
	assert.Equal(t, "info", line["level"], "a rate limit is not a warning")
	assert.Equal(t, "rate_limit_error", line["errorType"])
}
