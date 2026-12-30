package gateway

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeLine writes an event stream of one data line of mib MiB and its
// newline; it returns early when the request is canceled. canceled is set
// when it was.
func writeLine(w http.ResponseWriter, r *http.Request, mib int, canceled *atomic.Bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := bytes.Repeat([]byte("a"), 256<<10)
	_, _ = io.WriteString(w, "data: ")
	for i := 0; i < mib*4; i++ {
		if _, err := w.Write(chunk); err != nil || r.Context().Err() != nil {
			canceled.Store(true)
			return
		}
	}
	_, _ = io.WriteString(w, "\n\n")
}

// heapRise runs fn and returns how far the heap rose above its value
// before at its highest, sampled every 5 ms.
func heapRise(fn func()) int64 {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peak.Load() {
					peak.Store(m.HeapAlloc)
				}
			}
		}
	}()
	fn()
	close(stop)
	<-done
	return int64(peak.Load()) - int64(before.HeapAlloc)
}

// A stream line longer than 8 MiB ends the call as malformed: the heap
// holds no more than the bound, the upstream request is canceled, and the
// caller gets what came before the line. The same when the caller did not
// ask for a stream.
func TestStreamLineIsBounded(t *testing.T) {
	f, ant, _ := passFixture(t)
	const mib = 48
	var canceled atomic.Bool
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) { writeLine(w, r, mib, &canceled) })
	for i, stream := range []string{"true", "false"} {
		canceled.Store(false)
		var status int
		var got int64
		rise := heapRise(func() {
			resp, body := f.post(t, f.admin, "/v1/messages", `{"stream":`+stream+`,"model":"smart","max_tokens":64,"messages":[]}`, nil)
			status, got = resp.StatusCode, int64(len(body))
		})
		assert.Equal(t, http.StatusOK, status, "the 200 had gone out")
		assert.Less(t, got, int64(1<<20), "no part of the long line reaches the caller")
		assert.Less(t, rise, int64(32<<20), "the heap rose by %d bytes for a line of %d MiB", rise, mib)
		f.waitUsage(t, i+1)
		rec := f.usage.last(t)
		assert.Equal(t, OutcomeMalformed, rec.Error)
		assert.True(t, rec.Estimated)
		require.Eventually(t, canceled.Load, 2*time.Second, 10*time.Millisecond, "the upstream request is canceled")
	}
}

// A line under the bound but longer than the reader's buffer passes
// whole.
func TestALongLineUnderTheBoundPasses(t *testing.T) {
	f, ant, _ := passFixture(t)
	text := strings.Repeat("b", 3<<20)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\""+text+"\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":700000}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	resp, body := f.post(t, f.admin, "/v1/messages", `{"stream":true,"model":"smart","max_tokens":64,"messages":[]}`, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, body, text)
	f.waitUsage(t, 1)
	rec := f.usage.last(t)
	assert.Empty(t, rec.Error)
	assert.False(t, rec.Estimated)
	assert.EqualValues(t, 700000, rec.Usage.OutputTokens)
}

// The bound holds over NATS too.
func TestStreamLineIsBoundedOverNATS(t *testing.T) {
	connect := testNATS(t)
	var canceled atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeLine(w, r, 24, &canceled)
	})
	svc, err := natsapi.New(natsapi.Options{Service: "model-a1", Handler: mux})
	require.NoError(t, err)
	require.NoError(t, svc.Serve("", connect()))
	t.Cleanup(svc.Close)
	f := newFixture(t, func(o *Options) {
		o.Config.Upstreams["agent"] = Upstream{Kind: KindOpenAICompatible, BaseURL: "nats://model-a1/api/v1", ProviderPolicy: new(false), Timeout: 5 * time.Second}
		o.Config.Aliases["agent-chat"] = Alias{Type: TypeChat, Upstream: "agent", Model: "local"}
	})
	mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
	require.NoError(t, err)
	f.gw.MessengerClient = mc
	resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"agent-chat","messages":[{"role":"user","content":"hello"}]}`, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Less(t, len(body), 1<<20)
	f.waitUsage(t, 1)
	assert.Equal(t, OutcomeMalformed, f.usage.last(t).Error)
}

// leaveAfter posts body as id, reads the stream until a line holds
// marker, and leaves. It returns once the call's usage record is written.
func leaveAfter(t *testing.T, f *fixture, id identity, path, body, marker string, records int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.http.URL+path, strings.NewReader(body))
	req.Header.Set("x-api-key", id.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		if strings.Contains(line, marker) {
			break
		}
	}
	cancel()
	resp.Body.Close()
	f.waitUsage(t, records)
}

const streamBody = `{"model":"claude-opus-5-5","max_tokens":64000,"stream":true,"messages":[{"role":"user","content":"hello"}]}`

// messagesStream writes a messages stream of deltas text deltas of size
// bytes each, with content block events when blocks is set, then waits
// for the request's end or hold, then the closing events with 50,000
// output tokens. canceled is set when the request ended first.
func messagesStream(deltas, size int, blocks bool, hold time.Duration, canceled *atomic.Bool) func(w http.ResponseWriter, r *http.Request, n int) {
	text := strings.Repeat("w", size)
	return func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n")
		if blocks {
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		}
		for i := 0; i < deltas; i++ {
			_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n", text)
		}
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"last-delta\"}}\n\n")
		if blocks {
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			canceled.Store(true)
			return
		case <-time.After(hold):
		}
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":50000}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}
}

// A messages stream left after its last content block is read on to its
// usage: the upstream's own 50,000 output tokens are recorded. Left after
// its last delta with no block events, it is canceled at once and
// estimated from the 200,000 bytes of text that passed: within 25%.
func TestAStreamLeftAtItsEndIsCharged(t *testing.T) {
	f, ant, _ := passFixture(t)
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"claude-opus-5-5"}}))
	var canceled atomic.Bool

	ant.set(messagesStream(40, 5000, true, time.Second, &canceled))
	leaveAfter(t, f, f.user, "/v1/messages", streamBody, "content_block_stop", 1)
	rec := f.usage.last(t)
	assert.Equal(t, OutcomeCanceled, rec.Error)
	assert.False(t, rec.Estimated, "the upstream's own usage")
	assert.EqualValues(t, 50000, rec.Usage.OutputTokens)
	assert.EqualValues(t, 1000, rec.Usage.InputTokens)
	assert.EqualValues(t, 1_004_000, rec.Usage.CostMicros)
	assert.False(t, canceled.Load(), "the drain read the upstream to its end")

	ant.set(messagesStream(40, 5000, false, 3*time.Second, &canceled))
	leaveAfter(t, f, f.user, "/v1/messages", streamBody, "last-delta", 2)
	rec = f.usage.last(t)
	assert.Equal(t, OutcomeCanceled, rec.Error)
	assert.True(t, rec.Estimated)
	assert.InDelta(t, 50000, rec.Usage.OutputTokens, 50000*0.25)
	assert.Greater(t, rec.Usage.CostMicros, int64(4000), "above the input's cost")
	require.Eventually(t, canceled.Load, 2*time.Second, 10*time.Millisecond, "the upstream request is canceled")

	day, _, err := f.gw.spendOf(f.user.identity, time.Now().UTC())
	require.NoError(t, err)
	assert.Equal(t, 1_004_000+rec.Usage.CostMicros, day, "the budget is charged with the estimate")
	f.waitLog(t, `"estimated":true`)
}

// A chat stream left after finish_reason is read on through the drain to
// the usage chunk, whose reported cost is recorded.
func TestAChatStreamLeftAfterFinishIsDrained(t *testing.T) {
	f, _, or := passFixture(t)
	var canceled atomic.Bool
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 40; i++ {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"word%d \"}}]}\n\n", i)
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			canceled.Store(true)
			return
		case <-time.After(time.Second):
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":50000,\"cost\":0.25}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	leaveAfter(t, f, f.admin, "/v1/chat/completions", `{"model":"fast-cheap","stream":true,"messages":[{"role":"user","content":"hello"}]}`, "finish_reason", 1)
	rec := f.usage.last(t)
	assert.Equal(t, OutcomeCanceled, rec.Error)
	assert.False(t, rec.Estimated)
	assert.EqualValues(t, 250000, rec.Usage.CostMicros)
	assert.EqualValues(t, 50000, rec.Usage.OutputTokens)
	assert.False(t, canceled.Load())
}

// leavingWriter is a caller that leaves with the write that holds marker:
// it has the bytes, or, with broken set, the write fails.
type leavingWriter struct {
	*httptest.ResponseRecorder
	marker string
	broken bool
	leave  func()
}

func (w *leavingWriter) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(w.marker)) {
		return w.ResponseRecorder.Write(p)
	}
	if w.broken {
		go w.leave()
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseRecorder.Write(p)
	w.leave()
	return n, err
}

// A caller that leaves as soon as it has the answer's last content, or
// whose connection breaks on it, has left after the last content: the
// stream is read on to the upstream's own usage, on a server-sent stream
// and on Bedrock's event stream. The caller here is gone before the
// gateway's write returns.
func TestACallerGoneWithTheLastContentIsDrained(t *testing.T) {
	bedrock := newPassStub(t)
	f, ant, or := passFixture(t, func(o *Options) {
		o.Config.Upstreams["bedrock"] = Upstream{Kind: KindBedrock, Region: "us-west-2", BaseURL: bedrock.URL, Credential: "bedrock", Timeout: 2 * time.Second}
		o.Config.Aliases["claude-bedrock"] = Alias{Type: TypeMessages, Upstream: "bedrock", Model: "anthropic.claude-opus-5-5-v1:0", Prices: Prices{Input: "4", Output: "20", CacheRead: "0.20"}}
	})
	f.vault.set("bedrock", bedrockAPIKey)

	messages := []string{
		`{"type":"message_start","message":{"usage":{"input_tokens":1000,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50000}}`,
		`{"type":"message_stop"}`,
	}
	chat := []string{
		`{"choices":[{"delta":{"content":"hello"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":50000,"cost":0.25}}`,
		`[DONE]`,
	}
	data := func(ev string) []byte { return []byte("data: " + ev + "\n\n") }
	records := 0
	for _, tc := range []struct {
		name, path, model, ctype string
		stub                     *passStub
		events                   []string
		encode                   func(string) []byte
		marker                   string
	}{
		{"bedrock", "/v1/messages", "claude-bedrock", eventStreamType, bedrock, messages,
			func(ev string) []byte { return chunkFrame(t, []byte(ev)) }, `"content_block_stop"`},
		{"messages", "/v1/messages", "claude-opus-5-5", "text/event-stream", ant, messages, data, `"content_block_stop"`},
		{"chat", "/v1/chat/completions", "fast-cheap", "text/event-stream", or, chat, data, `"finish_reason"`},
	} {
		for _, broken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s broken=%t", tc.name, broken), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				// The upstream sends its last content, and the rest once
				// the caller has left.
				left, canceled := make(chan struct{}), make(chan struct{})
				tc.stub.set(func(w http.ResponseWriter, r *http.Request, n int) {
					w.Header().Set("Content-Type", tc.ctype)
					for _, ev := range tc.events {
						_, _ = w.Write(tc.encode(ev))
						w.(http.Flusher).Flush()
						if !strings.Contains(ev, tc.marker) {
							continue
						}
						select {
						case <-left:
						case <-r.Context().Done():
							close(canceled)
							return
						}
					}
				})
				w := &leavingWriter{ResponseRecorder: httptest.NewRecorder(), marker: tc.marker, broken: broken, leave: func() {
					if !broken {
						cancel()
					}
					// Time for the gateway to see it, and to cancel the
					// upstream request if it takes the caller for one that
					// left earlier.
					select {
					case <-canceled:
					case <-time.After(500 * time.Millisecond):
					}
					close(left)
				}}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, tc.path, strings.NewReader(
					`{"model":"`+tc.model+`","max_tokens":64000,"stream":true,"messages":[{"role":"user","content":"hello"}]}`))
				req.Header.Set("x-api-key", f.admin.token)
				f.gw.Srv.Handler.ServeHTTP(w, req)
				records++
				f.waitUsage(t, records)
				rec := f.usage.last(t)
				assert.Equal(t, OutcomeCanceled, rec.Error)
				assert.False(t, rec.Estimated, "the upstream's own usage")
				assert.EqualValues(t, 50000, rec.Usage.OutputTokens)
				assert.EqualValues(t, 1000, rec.Usage.InputTokens)
				if broken {
					assert.NotContains(t, w.Body.String(), "50000", "nothing is written after a write failed")
				}
			})
		}
	}
}

// A stream left half way through, at the upstream's own pace, is charged
// above its input, and the upstream request is canceled.
func TestAPacedStreamLeftEarly(t *testing.T) {
	f, ant, _ := passFixture(t)
	var canceled atomic.Bool
	var sent atomic.Int64
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		for i := 0; i < 60; i++ {
			select {
			case <-r.Context().Done():
				canceled.Store(true)
				return
			case <-time.After(10 * time.Millisecond):
			}
			_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"word%d \"}}\n\n", i)
			w.(http.Flusher).Flush()
			sent.Add(1)
		}
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":6000}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	leaveAfter(t, f, f.admin, "/v1/messages", streamBody, "word29 ", 1)
	rec := f.usage.last(t)
	assert.Equal(t, OutcomeCanceled, rec.Error)
	assert.True(t, rec.Estimated)
	assert.Greater(t, rec.Usage.OutputTokens, int64(1))
	assert.Greater(t, rec.Usage.CostMicros, int64(4000), "above the input's cost")
	require.Eventually(t, canceled.Load, 2*time.Second, 10*time.Millisecond)
	assert.Less(t, sent.Load(), int64(60))
}

// The drain ends at drainLimit, and at once when content starts again;
// either way the call is estimated and the upstream request canceled.
func TestTheDrainIsBounded(t *testing.T) {
	f, ant, _ := passFixture(t)
	old := drainLimit
	drainLimit = 300 * time.Millisecond
	t.Cleanup(func() { drainLimit = old })
	var canceled atomic.Bool

	ant.set(messagesStream(4, 400, true, 10*time.Second, &canceled))
	start := time.Now()
	leaveAfter(t, f, f.admin, "/v1/messages", streamBody, "content_block_stop", 1)
	assert.Less(t, time.Since(start), 5*time.Second)
	rec := f.usage.last(t)
	assert.True(t, rec.Estimated)
	assert.EqualValues(t, ceilDiv(int64(4*400+len("last-delta")), 4), rec.Usage.OutputTokens, "the content that passed")
	require.Eventually(t, canceled.Load, 2*time.Second, 10*time.Millisecond)

	// Another block starts after the caller left.
	canceled.Store(false)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0}\n\n")
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		for i := 0; i < 1000; i++ {
			if r.Context().Err() != nil {
				canceled.Store(true)
				return
			}
			_, _ = fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":%d}\n\n", i+1)
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	})
	start = time.Now()
	leaveAfter(t, f, f.admin, "/v1/messages", streamBody, "content_block_stop", 2)
	assert.Less(t, time.Since(start), 2*time.Second, "content after the caller left is not drained")
	assert.True(t, f.usage.last(t).Estimated)
	require.Eventually(t, canceled.Load, 2*time.Second, 10*time.Millisecond)
}

// An alias without prices is estimated at the last rate its upstream
// reported for it, and at 0 before any.
func TestAnEstimateOfAnUnpricedAlias(t *testing.T) {
	f, _, or := passFixture(t)
	f.gw.catalog().cfg.Aliases["or-free"] = Alias{Type: TypeChat, Upstream: "chat", Model: "vendor/m"}
	var whole atomic.Bool
	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\""+strings.Repeat("x", 4000)+"\"}}]}\n\n")
		w.(http.Flusher).Flush()
		if !whole.Load() {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1000,\"cost\":0.02}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	body := `{"model":"or-free","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	leaveAfter(t, f, f.admin, "/v1/chat/completions", body, "xxxx", 1)
	rec := f.usage.last(t)
	assert.True(t, rec.Estimated)
	assert.EqualValues(t, 1000, rec.Usage.OutputTokens)
	assert.Zero(t, rec.Usage.CostMicros, "no rate since the start")

	whole.Store(true)
	resp, _ := f.post(t, f.admin, "/v1/chat/completions", body, nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	f.waitUsage(t, 2)
	assert.EqualValues(t, 20000, f.usage.last(t).Usage.CostMicros)

	whole.Store(false)
	leaveAfter(t, f, f.admin, "/v1/chat/completions", body, "xxxx", 3)
	rec = f.usage.last(t)
	assert.True(t, rec.Estimated)
	// 1,000 output tokens and the body's input tokens (none was reported)
	// at 10 micros a token.
	assert.EqualValues(t, 10*(1000+ceilDiv(int64(len(body)), 4)), rec.Usage.CostMicros)
}
