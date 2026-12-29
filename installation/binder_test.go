package installation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// binderFixture is an admin server that exchanges one person's token.
type binderFixture struct {
	*Binder
	account, bearer string
	asked           atomic.Int32
	answer          atomic.Pointer[func(w http.ResponseWriter, audience string)]
	mint            func(audience string) string
	srv             *httptest.Server
	mu              sync.Mutex
	now             time.Time
}

func newBinderFixture(t *testing.T) *binderFixture {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	f := &binderFixture{now: time.Now()}
	f.account, err = kp.PublicKey()
	require.NoError(t, err)
	u, _, err := user.NewUser(&user.UserConfig{Email: "person@example.com", Password: "pw", AccountID: f.account}, kp)
	require.NoError(t, err)
	f.bearer, err = u.MintUserToken(kp, time.Hour)
	require.NoError(t, err)
	f.mint = func(audience string) string {
		token, err := u.MintBoundToken(kp, audience, time.Now().Add(10*time.Minute))
		require.NoError(t, err)
		return token
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked.Add(1)
		assert.Equal(t, client.ServiceTokenPath, r.URL.RequestURI())
		assert.Equal(t, "Bearer "+f.bearer, r.Header.Get("Authorization"), "with the bearer it replaces and no other")
		assert.Equal(t, f.account, r.Header.Get("X-Blackbox-AccountID"))
		var in client.ServiceTokenRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		if answer := f.answer.Load(); answer != nil {
			(*answer)(w, in.Audience)
			return
		}
		_ = json.NewEncoder(w).Encode(client.ServiceToken{Token: f.mint(in.Audience), Audience: in.Audience})
	}))
	t.Cleanup(f.srv.Close)
	f.Binder = NewBinder(f.srv.URL, f.srv.Client())
	f.Binder.now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	return f
}

func (f *binderFixture) add(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *binderFixture) answers(fn func(w http.ResponseWriter, audience string)) {
	if fn == nil {
		f.answer.Store(nil)
		return
	}
	f.answer.Store(&fn)
}

func TestABearerIsExchangedOnceForEachService(t *testing.T) {
	f := newBinderFixture(t)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			token, err := f.BindToken(t.Context(), f.account, f.bearer, "library")
			assert.NoError(t, err)
			claims, err := user.ValidateBoundToken(token, f.account)
			if assert.NoError(t, err) {
				assert.Equal(t, "library", claims.Audience)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, f.asked.Load())
	_, err := f.BindToken(t.Context(), f.account, f.bearer, "gate")
	require.NoError(t, err)
	assert.EqualValues(t, 2, f.asked.Load())
	f.add(6 * time.Minute)
	_, err = f.BindToken(t.Context(), f.account, f.bearer, "library")
	require.NoError(t, err)
	assert.EqualValues(t, 3, f.asked.Load(), "asked again after half of its life")

	// What is not exchanged asks nobody.
	bound := f.mint("library")
	for _, bearer := range []string{bound, client.APIKeyPrefix + "secret"} {
		same, err := f.BindToken(t.Context(), f.account, bearer, "gate")
		require.NoError(t, err)
		assert.Equal(t, bearer, same)
	}
	assert.EqualValues(t, 3, f.asked.Load())
	assert.Empty(t, f.asking)
}

func TestATokenInHandOutlivesTheAdminServersSilence(t *testing.T) {
	f := newBinderFixture(t)
	first, err := f.BindToken(t.Context(), f.account, f.bearer, "library")
	require.NoError(t, err)
	f.answers(func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusServiceUnavailable) })
	f.add(6 * time.Minute)
	for range 3 {
		same, err := f.BindToken(t.Context(), f.account, f.bearer, "library")
		require.NoError(t, err)
		assert.Equal(t, first, same)
	}
	assert.EqualValues(t, 2, f.asked.Load(), "after silence nothing is asked for a second")
	f.add(4 * time.Minute)
	_, err = f.BindToken(t.Context(), f.account, f.bearer, "library")
	assert.ErrorIs(t, err, ErrUnavailable, "and none is used at its end")
	f.answers(nil)
	f.add(2 * time.Second)
	_, err = f.BindToken(t.Context(), f.account, f.bearer, "library")
	assert.NoError(t, err)

	// A refusal is an answer: the token in hand is used no more.
	f.answers(func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusUnauthorized) })
	f.add(6 * time.Minute)
	_, err = f.BindToken(t.Context(), f.account, f.bearer, "library")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrUnavailable)
}

// Nothing is sent on but a token good at the service alone.
func TestAnAnswerThatIsNoTokenForTheServiceIsNone(t *testing.T) {
	f := newBinderFixture(t)
	for name, token := range map[string]string{"a whole token": f.bearer, "another service's": f.mint("gate"), "nothing": "", "no token": "x"} {
		f.answers(func(w http.ResponseWriter, _ string) {
			_ = json.NewEncoder(w).Encode(client.ServiceToken{Token: token})
		})
		f.add(2 * time.Second)
		got, err := f.BindToken(t.Context(), f.account, f.bearer, "library")
		assert.ErrorIs(t, err, ErrUnavailable, name)
		assert.Empty(t, got, name)
		assert.NotContains(t, err.Error(), f.bearer, name)
	}
	_, err := f.BindToken(t.Context(), f.account, "x", "library")
	assert.Error(t, err)
	// One whose caller has gone says nothing of the admin server.
	f.answers(nil)
	f.add(2 * time.Second)
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = f.BindToken(gone, f.account, f.bearer, "library")
	assert.Error(t, err)
	_, err = f.BindToken(t.Context(), f.account, f.bearer, "library")
	assert.NoError(t, err)
}
