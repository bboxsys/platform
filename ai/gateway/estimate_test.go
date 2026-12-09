package gateway

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Bedrock stream (AWS event-stream frames) whose caller leaves after
// its last content is drained to the upstream's own usage; one left in
// the middle of its content is canceled upstream at once and estimated.
func TestABedrockStreamLeftAtItsEndIsDrained(t *testing.T) {
	stub := newCloudStub(t)
	stub.setAuth("key")
	ev := func(s string) []byte { return chunkFrame(t, []byte(s)) }
	start := [][]byte{
		ev(`{"type":"message_start","message":{"usage":{"input_tokens":1000,"output_tokens":1}}}`),
		ev(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		ev(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("w", 4000) + `"}}`),
	}
	head := append(append([][]byte{}, start...), ev(`{"type":"content_block_stop","index":0}`))
	tail := [][]byte{
		ev(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50000}}`),
		ev(`{"type":"message_stop"}`),
	}
	var mid, canceled atomic.Bool
	var sent atomic.Int64
	stub.on("/model/anthropic.claude-opus-5-5-v1%3A0/invoke-with-response-stream", func(w http.ResponseWriter, req cloudReq) {
		w.Header().Set("Content-Type", eventStreamType)
		fl := w.(http.Flusher)
		if mid.Load() {
			for _, fr := range start {
				_, _ = w.Write(fr)
			}
			fl.Flush()
			for i := 0; i < 400; i++ {
				time.Sleep(10 * time.Millisecond)
				if _, err := w.Write(ev(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"more "}}`)); err != nil {
					canceled.Store(true)
					return
				}
				fl.Flush()
				sent.Add(1)
			}
			return
		}
		for _, fr := range head {
			_, _ = w.Write(fr)
		}
		fl.Flush()
		time.Sleep(500 * time.Millisecond)
		for _, fr := range tail {
			_, _ = w.Write(fr)
		}
		fl.Flush()
	})
	f := cloudFixture(t, stub)
	f.vault.set("bedrock", bedrockAPIKey)
	leaveAfter(t, f, f.admin, "/v1/messages", messagesFor("claude-bedrock", true), "content_block_stop", 1)
	rec := f.usage.last(t)
	assert.False(t, rec.Estimated, "the upstream's own usage, through the drain")
	assert.EqualValues(t, 50000, rec.Usage.OutputTokens)

	mid.Store(true)
	leaveAfter(t, f, f.admin, "/v1/messages", messagesFor("claude-bedrock", true), "wwww", 2)
	rec = f.usage.last(t)
	assert.True(t, rec.Estimated)
	assert.Equal(t, OutcomeCanceled, rec.Error)
	require.Eventually(t, canceled.Load, 3*time.Second, 10*time.Millisecond, "the upstream request is canceled")
	assert.Less(t, sent.Load(), int64(400))
}
