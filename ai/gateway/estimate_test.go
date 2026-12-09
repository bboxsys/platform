package gateway

import (
	"io"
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

// An alias without prices is estimated at the highest rate a whole call
// of it reported: a call that reports a lower rate, an input-heavy one or
// a small one, does not lower what the next estimate is priced at, and a
// call of fewer than minRateTokens tokens sets no rate.
func TestTheEstimateRateIsNotLoweredByACall(t *testing.T) {
	f, _, or := passFixture(t)
	f.gw.cfg.Aliases["or-free"] = Alias{Type: TypeChat, Upstream: "chat", Model: "vendor/m"}
	// mode 0: the stream that is left; 1: an input-heavy whole call; 2:
	// an output-heavy whole call; 3: a small call at a high rate. Input
	// $3/M, output $15/M.
	var mode atomic.Int32
	whole := map[int32]string{
		1: `"prompt_tokens":100000,"completion_tokens":1,"cost":0.300015`,
		2: `"prompt_tokens":1,"completion_tokens":100000,"cost":1.500003`,
		3: `"prompt_tokens":10,"completion_tokens":10,"cost":0.02`,
	}
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		m := mode.Load()
		if m == 0 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\""+strings.Repeat("x", 40000)+"\"}}]}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{"+whole[m]+"}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	body := `{"model":"or-free","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	records := 0
	call := func(m int32) {
		mode.Store(m)
		resp, _ := f.post(t, f.admin, "/v1/chat/completions", body, nil)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		records++
		f.waitUsage(t, records)
	}
	leave := func() int64 {
		mode.Store(0)
		records++
		leaveAfter(t, f, f.admin, "/v1/chat/completions", body, "xxxx", records)
		rec := f.usage.last(t)
		require.True(t, rec.Estimated)
		return rec.Usage.CostMicros
	}
	tokens := 10000 + ceilDiv(int64(len(body)), 4)

	call(3)
	assert.Zero(t, leave(), "a small call sets no rate")
	call(1)
	assert.InDelta(t, 3*tokens, leave(), 2, "the input-heavy rate")
	call(2)
	high := leave()
	assert.InDelta(t, 15*tokens, high, 2, "the output-heavy rate")
	call(1)
	call(3)
	assert.Equal(t, high, leave(), "an input-heavy call and a small one do not lower the rate")
}
