package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawPost opens a connection and sends the headers of a POST declaring
// size bytes of body, then head, then pad bytes of padding in the
// background, and no more.
func rawPost(t *testing.T, addr, path, token string, size int, head string, pad ...int) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	_, err = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: gateway\r\nX-Api-Key: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", path, token, size, head)
	require.NoError(t, err)
	if len(pad) > 0 {
		// A server that answers without reading may close the connection
		// under the writer: its error is not the test's.
		go func() { _, _ = c.Write(bytes.Repeat([]byte("a"), pad[0])) }()
	}
	return c
}

// statusLine reads the status line of the answer on c, within d.
func statusLine(t *testing.T, c net.Conn, d time.Duration) string {
	t.Helper()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(d)))
	line, err := bufio.NewReader(c).ReadString('\n')
	require.NoError(t, err, "no answer within %s", d)
	return strings.TrimSpace(line)
}

// An identity with no grant is answered 403 on every model route before
// any of its body is read: 16 connections that declare 32 MiB each and
// send a few bytes hold no memory.
func TestNoGrantIsAnsweredBeforeTheBody(t *testing.T) {
	f, _, _ := passFixture(t)
	addr := f.http.Listener.Addr().String()
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens", "/v1/chat/completions", "/v1/embeddings", "/v1/rerank", "/api/v1/messages"} {
		c := rawPost(t, addr, path, f.nobody.token, MaxPassThroughBytes, `{"model":"claude-opus-5-5",`)
		assert.Equal(t, "HTTP/1.1 403 Forbidden", statusLine(t, c, 5*time.Second), path)
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	const conns = 16
	var answered atomic.Int64
	var wg sync.WaitGroup
	for range conns {
		c := rawPost(t, addr, "/v1/messages", f.nobody.token, MaxPassThroughBytes, `{"model":"claude-opus-5-5","pad":"`, 1<<20)
		wg.Go(func() {
			if statusLine(t, c, 5*time.Second) == "HTTP/1.1 403 Forbidden" {
				answered.Add(1)
			}
		})
	}
	wg.Wait()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	assert.EqualValues(t, conns, answered.Load())
	grew := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	assert.Less(t, grew, int64(16<<20), "the heap grew by %d bytes", grew)
	f.waitLog(t, `"outcome":"no_grant"`)
}

// waitLog waits for a log line holding s: a logger publishes its lines
// from a goroutine of its own, so one may come after the answer it is about.
func (f *fixture) waitLog(t *testing.T, s string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Contains(f.logs.all(), s) }, 20*time.Second, 10*time.Millisecond, s)
}

// holdUpstream makes the stub hold every call until release is closed,
// then answer a messages body of 100,000 input and 10,000 output tokens:
// $0.60 at the prices of claude-opus-5-5.
func holdUpstream(p *passStub, arrived *atomic.Int64, release <-chan struct{}) {
	p.set(func(w http.ResponseWriter, r *http.Request, n int) {
		arrived.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":100000,"output_tokens":10000}}`)
	})
}

// Of 50 calls of one identity started at once against a $1 budget at
// $0.60 a call, 8 run and 42 are answered 429 in_flight, which a client
// retries; the spend stays within $1 + 8 x $0.60.
func TestCallsInFlightAreBounded(t *testing.T) {
	f, ant, _ := passFixture(t)
	f.gw.cfg.Budget = Budget{DailyUSD: "1"}
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"claude-opus-5-5"}}))
	var arrived atomic.Int64
	release := make(chan struct{})
	holdUpstream(ant, &arrived, release)

	const n = 50
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: n, MaxConnsPerHost: n}}
	var ok, refused atomic.Int64
	var mu sync.Mutex
	var refusals []*http.Response
	var bodies []string
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/v1/messages", strings.NewReader(`{"model":"claude-opus-5-5","max_tokens":64,"messages":[]}`))
			req.Header.Set("x-api-key", f.user.token)
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusTooManyRequests:
				mu.Lock()
				refusals = append(refusals, resp)
				bodies = append(bodies, string(raw))
				mu.Unlock()
				if refused.Add(1) == n-DefaultMaxInFlight {
					close(release)
				}
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, DefaultMaxInFlight, ok.Load())
	assert.EqualValues(t, n-DefaultMaxInFlight, refused.Load())
	assert.EqualValues(t, DefaultMaxInFlight, arrived.Load(), "a refused call never reaches the upstream")
	require.NotEmpty(t, refusals)
	assert.Equal(t, "1", refusals[0].Header.Get("Retry-After"))
	assert.Equal(t, "true", refusals[0].Header.Get("X-Should-Retry"))
	var e AnthropicErrorBody
	require.NoError(t, json.Unmarshal([]byte(bodies[0]), &e))
	assert.Equal(t, "rate_limit_error", e.Error.Type, "the messages routes answer in Anthropic's shape")

	// The charge is written after the answer has gone out.
	var day int64
	require.Eventually(t, func() bool {
		day, _, _ = f.gw.spendOf(f.user.identity, time.Now().UTC())
		return day >= DefaultMaxInFlight*600_000
	}, 2*time.Second, 10*time.Millisecond)
	assert.LessOrEqual(t, day, int64(1_000_000+DefaultMaxInFlight*600_000))
	f.waitLog(t, `"outcome":"in_flight"`)

	// Once the slots are free again, the next call meets the spent budget.
	require.Eventually(t, func() bool {
		resp, _ := f.post(t, f.user, "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64,"messages":[]}`, nil)
		return resp.StatusCode == http.StatusTooManyRequests && resp.Header.Get("X-Should-Retry") == "false"
	}, 2*time.Second, 20*time.Millisecond, "a spent budget is a 429 not to retry")
}

// The bound counts per identity: an administrator is held to it, a
// gateway key counts against its owner, count_tokens counts, another
// identity is not affected; a chat call's 429 is too_many_in_flight.
func TestInFlightIsPerIdentity(t *testing.T) {
	f, ant, or := passFixture(t)
	f.gw.inflight = newInflight(1)
	key := f.createKey(t, f.admin, "laptop", 1)
	var arrived atomic.Int64
	release := make(chan struct{})
	holdUpstream(ant, &arrived, release)

	done := make(chan int, 1)
	go func() {
		resp, _ := f.post(t, f.admin, "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64,"messages":[]}`, nil)
		done <- resp.StatusCode
	}()
	require.Eventually(t, func() bool { return arrived.Load() == 1 }, 2*time.Second, 5*time.Millisecond)

	resp, _ := f.post(t, asKey(key.Key), "/v1/messages/count_tokens", `{"model":"claude-opus-5-5","messages":[]}`, nil)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode, "the key counts against its owner, and count_tokens counts")
	resp, body := f.post(t, f.admin, "/v1/chat/completions", `{"model":"fast-cheap","messages":[]}`, nil)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	var e ErrorBody
	require.NoError(t, json.Unmarshal([]byte(body), &e))
	assert.Equal(t, errInFlight, e.Error.Type)
	r := f.do(t, f.admin, http.MethodPost, "/v1/embeddings", map[string]any{"model": "embed", "input": "x"}, true)
	assert.Equal(t, http.StatusTooManyRequests, r.status, "embeddings counts")

	or.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"fast-cheap"}}))
	resp, _ = f.post(t, f.user, "/v1/chat/completions", `{"model":"fast-cheap","messages":[]}`, nil)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "another identity has slots of its own")

	close(release)
	assert.Equal(t, http.StatusOK, <-done)
	require.Eventually(t, func() bool {
		resp, _ := f.post(t, asKey(key.Key), "/v1/messages", `{"model":"claude-opus-5-5","max_tokens":64,"messages":[]}`, nil)
		return resp.StatusCode == http.StatusOK
	}, 2*time.Second, 20*time.Millisecond, "the slot is given back")
}

// 100 calls of one identity with a grant, each declaring 32 MiB of body
// and sending 1 MiB: 8 are read, the 92 others are answered 429 before
// their bodies.
func TestInFlightBoundsTheBodiesHeld(t *testing.T) {
	f, _, _ := passFixture(t)
	require.NoError(t, f.gw.putGrant(Grant{Identity: f.user.identity, Aliases: []string{"claude-opus-5-5"}}))
	addr := f.http.Listener.Addr().String()
	const n = 100
	conns := make([]net.Conn, n)
	for i := range n {
		conns[i] = rawPost(t, addr, "/v1/messages", f.user.token, MaxPassThroughBytes, `{"model":"claude-opus-5-5","pad":"`, 1<<20)
	}
	refused := 0
	held := 0
	for _, c := range conns {
		require.NoError(t, c.SetReadDeadline(time.Now().Add(300*time.Millisecond)))
		line, err := bufio.NewReader(c).ReadString('\n')
		switch {
		case strings.HasPrefix(line, "HTTP/1.1 429"):
			refused++
		case err != nil:
			held++
		}
	}
	assert.Equal(t, n-DefaultMaxInFlight, refused)
	assert.Equal(t, DefaultMaxInFlight, held)
}

func TestMaxInFlightConfig(t *testing.T) {
	cfg, unknown, err := ParseConfig(map[string]any{"budget": map[string]any{"daily_usd": "5", "max_in_flight": 3}})
	require.NoError(t, err)
	assert.Empty(t, unknown)
	assert.Equal(t, 3, cfg.Budget.InFlight())
	assert.Equal(t, DefaultMaxInFlight, Budget{}.InFlight())
	for _, bad := range []int{-1, MaxInFlightLimit + 1} {
		err := Config{Budget: Budget{MaxInFlight: bad}}.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "gateway_server.budget.max_in_flight")
	}
	require.NoError(t, Config{Budget: Budget{MaxInFlight: MaxInFlightLimit}}.Validate())
	// Not part of a grant's budget.
	raw, err := json.Marshal(Budget{DailyUSD: "1", MaxInFlight: 3})
	require.NoError(t, err)
	assert.JSONEq(t, `{"daily_usd":"1"}`, string(raw))
}

// stall sends the head of a body to h and then nothing; it returns the
// status line the server answers with.
func stall(t *testing.T, addr, token string) string {
	t.Helper()
	c := rawPost(t, addr, "/v1/messages", token, 4096, `{"model":"claude-opus-5-5",`)
	return statusLine(t, c, 10*time.Second)
}

func shortBodyTimeout(t *testing.T) {
	t.Helper()
	old := bodyIdleTimeout
	bodyIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { bodyIdleTimeout = old })
}

// A body that stops arriving is answered 408 body_timeout, and one that
// keeps arriving, however slowly, is read to its end.
func TestBodyStallIsCut(t *testing.T) {
	f, ant, _ := passFixture(t)
	shortBodyTimeout(t)
	ant.set(func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	// The handler alone, with the caller already resolved, as a gateway
	// key would leave it: no middleware between it and the connection.
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller := Caller{Account: f.home.id, Identity: f.admin.identity, Kind: CallerUser, Admin: true}
		f.gw.handleMessages(w, r.WithContext(withCaller(r.Context(), caller)))
	}))
	t.Cleanup(direct.Close)
	addr := direct.Listener.Addr().String()
	start := time.Now()
	assert.Equal(t, "HTTP/1.1 408 Request Timeout", stall(t, addr, ""))
	assert.Less(t, time.Since(start), 5*time.Second)
	f.waitLog(t, `"outcome":"body_timeout"`)

	// A slow body that never pauses for the whole timeout passes.
	body := []byte(`{"model":"claude-opus-5-5","max_tokens":64,"messages":[],"pad":"` + strings.Repeat("a", 40) + `"}`)
	c := rawPost(t, addr, "/v1/messages", "", len(body), "")
	for i := 0; i < len(body); i += 8 {
		_, err := c.Write(body[i:min(i+8, len(body))])
		require.NoError(t, err)
		time.Sleep(100 * time.Millisecond)
	}
	assert.Equal(t, "HTTP/1.1 200 OK", statusLine(t, c, 5*time.Second), "the deadline moves as bytes arrive (the body took %s)", 100*time.Millisecond*time.Duration((len(body)+7)/8))
}

// Behind the server's own middleware (LogRequest's writer), the deadline
// still reaches the connection.
func TestBodyStallIsCutBehindLogRequest(t *testing.T) {
	f, _, _ := passFixture(t)
	shortBodyTimeout(t)
	addr := f.http.Listener.Addr().String()
	assert.Equal(t, "HTTP/1.1 408 Request Timeout", stall(t, addr, f.admin.token))
	for _, path := range []string{"/v1/embeddings", "/v1/chat/completions"} {
		c := rawPost(t, addr, path, f.admin.token, 4096, `{"model":`)
		assert.Equal(t, "HTTP/1.1 408 Request Timeout", statusLine(t, c, 10*time.Second), path)
	}
}

// A call holds its slot while its body is read, and gives it back when
// the caller goes.
func TestTheSlotIsHeldWhileTheBodyIsRead(t *testing.T) {
	f, _, _ := passFixture(t)
	f.gw.inflight = newInflight(1)
	addr := f.http.Listener.Addr().String()
	first := rawPost(t, addr, "/v1/messages", f.admin.token, 1<<20, `{"model":`)
	// The first call holds the slot while its body stalls.
	time.Sleep(100 * time.Millisecond)
	second := rawPost(t, addr, "/v1/messages", f.admin.token, 1<<20, `{"model":`)
	assert.Equal(t, "HTTP/1.1 429 Too Many Requests", statusLine(t, second, 5*time.Second))
	_ = first.Close()
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, f.http.URL+"/v1/messages", bytes.NewReader([]byte(`{"model":"none"}`)))
		req.Header.Set("x-api-key", f.admin.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusNotFound
	}, 5*time.Second, 50*time.Millisecond, "the slot comes back when the caller goes")
}
