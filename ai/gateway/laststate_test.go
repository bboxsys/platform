package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeCounter counts the gateway's last-call writes and can make them
// fail.
type writeCounter struct {
	mu    sync.Mutex
	names []string
	fail  bool
}

func (c *writeCounter) attach(gw *Server) {
	write := gw.putLastState
	gw.putLastState = func(name string, rec lastState) error {
		c.mu.Lock()
		c.names = append(c.names, name)
		fail := c.fail
		c.mu.Unlock()
		if fail {
			return errors.New("store unavailable")
		}
		return write(name, rec)
	}
}

func (c *writeCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.names)
}

func upstreamsView(t *testing.T, f *fixture, url string) map[string]UpstreamStatus {
	t.Helper()
	req, err := http.NewRequest("GET", url+"/api/v1/gateway/upstreams", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.admin.token)
	req.Header.Set(AccountHeader, f.admin.account)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var ups []UpstreamStatus
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&ups))
	out := map[string]UpstreamStatus{}
	for _, u := range ups {
		out[u.Name] = u
	}
	return out
}

func TestLastCallSurvivesARestart(t *testing.T) {
	var opts Options
	f := newFixture(t, func(o *Options) {
		opts = *o
		so := *o.Server
		opts.Server = &so
	})
	embed := map[string]any{"model": "embed", "input": []string{"a"}}
	require.Equal(t, http.StatusOK, f.do(t, f.user, "POST", "/v1/embeddings", embed, true).status)
	f.up.set(func(u *upstreamStub) { u.status = http.StatusTooManyRequests })
	require.Equal(t, http.StatusBadGateway, f.do(t, f.user, "POST", "/v1/embeddings", embed, true).status)
	f.up.set(func(u *upstreamStub) { u.status = 0 })
	// Not due: the same kind within the minute; the close writes it.
	require.Equal(t, http.StatusOK, f.do(t, f.user, "POST", "/v1/embeddings", embed, true).status)

	before := upstreamsView(t, f, f.http.URL)
	require.NotNil(t, before["openrouter"].LastOKAt)
	require.NotNil(t, before["openrouter"].LastErrorAt)
	assert.Equal(t, "status_429", before["openrouter"].LastError)
	assert.Nil(t, before["local"].LastOKAt)

	// A record of an upstream no longer configured is pruned at start.
	require.NoError(t, f.gw.st.PutOne(lastStatePrefix+"gone", lastState{LastError: "timeout"}))

	f.http.Close()
	f.gw.Close()

	gw, err := NewServer(opts)
	require.NoError(t, err)
	srv := httptest.NewServer(gw.Srv.Handler)
	t.Cleanup(func() {
		srv.Close()
		gw.Close()
	})
	after := upstreamsView(t, f, srv.URL)
	for _, name := range []string{"openrouter", "local"} {
		assert.Equal(t, before[name].LastError, after[name].LastError, name)
		assert.Equal(t, before[name].LastErrorAt, after[name].LastErrorAt, name)
		assert.Equal(t, before[name].LastOKAt, after[name].LastOKAt, name)
	}
	exists, err := gw.st.GetKeyExists(lastStatePrefix + "gone")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestLastCallWritesAreCoalesced(t *testing.T) {
	f := newFixture(t)
	writes := &writeCounter{}
	writes.attach(f.gw)
	embed := map[string]any{"model": "embed", "input": []string{"a"}}
	call := func(status, n int) {
		t.Helper()
		f.up.set(func(u *upstreamStub) { u.status = status })
		for range n {
			f.do(t, f.user, "POST", "/v1/embeddings", embed, true)
		}
	}

	call(0, 5)
	assert.Equal(t, 1, writes.count(), "the first outcome is written, the rest of the same kind are not")
	call(http.StatusTooManyRequests, 3)
	assert.Equal(t, 2, writes.count(), "ok to failed")
	call(http.StatusInternalServerError, 2)
	assert.Equal(t, 3, writes.count(), "another error kind")
	call(0, 2)
	assert.Equal(t, 4, writes.count(), "failed to ok")

	// A record more than a minute old is written again.
	up := f.gw.catalog().upstreams["openrouter"]
	up.mu.Lock()
	up.savedAt = up.savedAt.Add(-2 * lastStateInterval)
	up.mu.Unlock()
	call(0, 1)
	assert.Equal(t, 5, writes.count())

	// What is pending is written on close, once.
	call(0, 3)
	assert.Equal(t, 5, writes.count())
	f.gw.Close()
	assert.Equal(t, 6, writes.count())
	writes.mu.Lock()
	defer writes.mu.Unlock()
	for _, name := range writes.names {
		assert.Equal(t, "openrouter", name)
	}
}

func TestLastCallWriteFailureDoesNotFailACall(t *testing.T) {
	f := newFixture(t)
	writes := &writeCounter{fail: true}
	writes.attach(f.gw)
	embed := map[string]any{"model": "embed", "input": []string{"a"}}
	for range 4 {
		assert.Equal(t, http.StatusOK, f.do(t, f.user, "POST", "/v1/embeddings", embed, true).status)
	}
	assert.Equal(t, 1, writes.count(), "a failed write is not tried again on every call")
	view := upstreamsView(t, f, f.http.URL)
	assert.NotNil(t, view["openrouter"].LastOKAt, "the view answers from memory")
	assert.Contains(t, f.logs.all(), "store_write")
	f.gw.Close()
	assert.Equal(t, 2, writes.count(), "the close tries what is pending again")
}
