package installation

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/clientip"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// from is a request of a client address.
func from(address string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = address
	return r
}

// heldIdentities asks an admin server that answers a question of an API key
// only when it is let: one for each value of let, all once it is closed.
func heldIdentities(t *testing.T, valid string) (ids *Identities, let chan struct{}, out *atomic.Int64) {
	t.Helper()
	f := newIdentitiesFixture(t)
	f.admin.set(func() {
		k := f.admin.ids[f.key]
		k.KeyID = "k1"
		f.admin.keys[valid] = k
	})
	let, out = make(chan struct{}), new(atomic.Int64)
	admin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte("bbk_")) {
			out.Add(1)
			defer out.Add(-1)
			<-let
		}
		f.admin.ServeHTTP(w, r)
	}))
	t.Cleanup(admin.Close)
	ids, err := NewIdentities(IdentitiesOptions{AdminURL: admin.URL, Client: admin.Client(), Account: "A", Token: func() (string, error) { return "own-token", nil }})
	require.NoError(t, err)
	return ids, let, out
}

// waits is how many questions wait for their turn.
func (t *turns) waits() (n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, a := range t.waiting {
		n += a.questions.Len()
	}
	return n
}

// However many keys one address sends, a key of another address has one of the
// next turns, and none of the first is refused.
func TestTheKeysOfOneAddressWaitBehindEachOther(t *testing.T) {
	const valid = "bbk_somebodys"
	ids, let, out := heldIdentities(t, valid)
	free := sync.OnceFunc(func() { close(let) })
	defer free()
	var wg sync.WaitGroup
	var unanswered atomic.Int64
	const many = 10 * askingAPIKeys
	for n := range many {
		wg.Go(func() {
			if _, ok, err := ids.ResolveRequestAPIKey(from("192.0.2.1:1000"), fmt.Sprintf("bbk_madeup%d", n)); ok || err != nil {
				unanswered.Add(1)
			}
		})
	}
	require.Eventually(t, func() bool { return out.Load() == askingAPIKeys && ids.keyTurns.waits() == many-askingAPIKeys }, 10*time.Second, time.Millisecond)
	found := make(chan bool, 1)
	go func() {
		_, ok, err := ids.ResolveRequestAPIKey(from("192.0.2.2:1000"), valid)
		found <- ok && err == nil
	}()
	require.Eventually(t, func() bool { return ids.keyTurns.waits() == many-askingAPIKeys+1 }, 10*time.Second, time.Millisecond)
	// Those that are out are answered and as many more: far fewer than wait.
	for range 2 * askingAPIKeys {
		let <- struct{}{}
	}
	select {
	case ok := <-found:
		assert.True(t, ok)
	case <-time.After(10 * time.Second):
		t.Error("a key of another address waits for all of the first")
	}
	free()
	wg.Wait()
	assert.Zero(t, unanswered.Load(), "each made-up key is nobody's, and none unanswered")
	assert.Zero(t, ids.keyTurns.waits())
	assert.Empty(t, ids.keyTurns.waiting)
	assert.Equal(t, askingAPIKeys, ids.keyTurns.free)
}

func TestTheAddressAQuestionCountsUnder(t *testing.T) {
	clientip.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")})
	defer clientip.SetTrustedProxies(nil)
	for _, c := range []struct{ peer, forwarded, want string }{
		{"192.0.2.1:1000", "", "192.0.2.1"},
		{"192.0.2.1:1000", "203.0.113.9", "192.0.2.1"}, // no trusted proxy: what it says is not read
		{"198.51.100.7:1000", "203.0.113.9", "203.0.113.9"},
		{"[2001:db8:1:2:3::4]:1000", "", "2001:db8:1:2::"},
		{":0", "", ""},
	} {
		r := from(c.peer)
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		assert.Equal(t, c.want, addressOf(r), "%+v", c)
	}
}
