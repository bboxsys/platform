package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMessagesPassesCacheControlAndEffort: on the anthropic passthrough a
// top-level cache_control (the request's automatic breakpoint) and
// output_config.effort reach the upstream unchanged, streamed or not; only
// the model is rewritten.
func TestMessagesPassesCacheControlAndEffort(t *testing.T) {
	f, ant, _ := passFixture(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 2 { // the second call streams
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	for i, stream := range []string{"false", "true"} {
		in := `{"model":"smart","stream":` + stream + `,"max_tokens":64,` +
			`"cache_control":{"type":"ephemeral","ttl":"1h"},` +
			`"output_config":{"effort":"high"},"thinking":{"type":"adaptive"},` +
			`"system":"you are terse","messages":[{"role":"user","content":"hello"}]}`
		resp, body := f.post(t, f.admin, "/v1/messages", in, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode, body)

		got := ant.call(i)
		want := strings.Replace(in, `"smart"`, `"claude-sonnet-5-5"`, 1)
		assert.Equal(t, want, string(got.body), "stream %s: the body goes upstream byte for byte but the model", stream)
		var sent struct {
			CacheControl map[string]any `json:"cache_control"`
			OutputConfig map[string]any `json:"output_config"`
		}
		require.NoError(t, json.Unmarshal(got.body, &sent))
		assert.Equal(t, map[string]any{"type": "ephemeral", "ttl": "1h"}, sent.CacheControl, stream)
		assert.Equal(t, map[string]any{"effort": "high"}, sent.OutputConfig, stream)
	}
}
