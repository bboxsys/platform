package client

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock is a clock the tests move by hand.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func newFakeClock() *fakeClock           { return &fakeClock{t: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)} }
func signInAuth(st IdentityStore, c *fakeClock) *Auth {
	a := NewAuth(AuthConfig{BasicAuth: true, Store: st, Logger: testLogger()})
	a.now = c.now
	return a
}

// signIn sends a Basic request from addr through the wrapper.
func signIn(auth *Auth, wrap func(http.HandlerFunc) http.HandlerFunc, addr, accountID, userID, authorization string) (*httptest.ResponseRecorder, bool) {
	called := false
	r := ctxReq(accountID, accountID, userID)
	r.RemoteAddr = addr + ":40000"
	r.Header.Set("authorization", authorization)
	rr := httptest.NewRecorder()
	wrap(okHandler(&called)).ServeHTTP(rr, r)
	return rr, called
}

// TestMalformedBasicAnswers401: a Basic credential that is not base64, or
// holds no colon, answers 401 on both wrappers and reaches no handler
// (a malformed Basic header answers 401 once and reaches no handler).
func TestMalformedBasicAnswers401(t *testing.T) {
	st := newFakeStore()
	auth := signInAuth(st, newFakeClock())
	for _, header := range []string{
		"Basic !!!!",
		"Basic " + base64.StdEncoding.EncodeToString([]byte("no-colon-here")),
	} {
		for name, wrap := range map[string]func(http.HandlerFunc) http.HandlerFunc{"Basic": auth.Basic, "BasicOrBearer": auth.BasicOrBearer} {
			t.Run(name+"/"+header, func(t *testing.T) {
				rr, called := signIn(auth, wrap, "192.0.2.1", "acct", "user", header)
				assert.Equal(t, http.StatusUnauthorized, rr.Code)
				assert.False(t, called)
				assert.Equal(t, 1, strings.Count(rr.Body.String(), "unauthorized"), "one answer")
			})
		}
	}
}

// TestSignInLockout covers 0041's lock: five failures within the window lock
// password sign-in for fifteen minutes, answered 403 with Retry-After before
// the password is checked; the lock then ends by itself, a success clears
// the count, and failures further apart than the window never lock. The
// count is kept for a user that had no activity record.
func TestSignInLockout(t *testing.T) {
	const acct, uid = "acct", "acct:someone@example.com"
	setup := func() (*fakeStore, *fakeClock, *Auth) {
		st := newFakeStore()
		st.passwords[key(acct, uid)] = "right"
		c := newFakeClock()
		return st, c, signInAuth(st, c)
	}
	tries := 0
	try := func(auth *Auth, password string) *httptest.ResponseRecorder {
		// Each try from its own address: the address limit is not under test.
		tries++
		rr, _ := signIn(auth, auth.Basic, "198.51.100."+strconv.Itoa(tries), acct, uid, basicHeader("someone@example.com", password))
		return rr
	}

	t.Run("five failures lock, the lock ends by itself", func(t *testing.T) {
		st, c, auth := setup()
		for i := 0; i < LoginFailureLimit; i++ {
			require.Equal(t, http.StatusUnauthorized, try(auth, "wrong").Code, "try %d", i+1)
			c.add(time.Minute)
		}
		a, err := st.GetActivity(acct, uid)
		require.NoError(t, err, "the record is made for a user without one")
		require.True(t, a.Locked)
		reads := st.reads
		rr := try(auth, "right")
		require.Equal(t, http.StatusForbidden, rr.Code, "the sixth try is refused, the right password too")
		assert.JSONEq(t, `{"error":"account locked"}`, rr.Body.String())
		retry, err := strconv.Atoi(rr.Header().Get("Retry-After"))
		require.NoError(t, err)
		assert.Equal(t, int((LoginLockDuration - time.Minute).Seconds()), retry)
		assert.Equal(t, reads+1, st.reads, "the password is not checked while locked")

		c.add(LoginLockDuration)
		require.Equal(t, http.StatusOK, try(auth, "right").Code, "the lock has ended")
		a, _ = st.GetActivity(acct, uid)
		assert.False(t, a.Locked)
		assert.Zero(t, a.FailedLoginCount, "a success clears the count")
	})

	t.Run("a success clears the count", func(t *testing.T) {
		_, _, auth := setup()
		for i := 0; i < LoginFailureLimit-1; i++ {
			require.Equal(t, http.StatusUnauthorized, try(auth, "wrong").Code)
		}
		require.Equal(t, http.StatusOK, try(auth, "right").Code)
		for i := 0; i < LoginFailureLimit-1; i++ {
			require.Equal(t, http.StatusUnauthorized, try(auth, "wrong").Code)
		}
		require.Equal(t, http.StatusOK, try(auth, "right").Code, "four and four never lock")
	})

	t.Run("failures outside the window are not counted", func(t *testing.T) {
		_, c, auth := setup()
		for i := 0; i < 3*LoginFailureLimit; i++ {
			require.Equal(t, http.StatusUnauthorized, try(auth, "wrong").Code)
			c.add(LoginFailureWindow/3 + time.Second)
		}
		require.Equal(t, http.StatusOK, try(auth, "right").Code)
	})

	t.Run("a lock of an earlier release ends after the lock's time", func(t *testing.T) {
		st, _, auth := setup()
		st.activities[key(acct, uid)] = user.Activity{ID: uid, Locked: true, FailedLoginCount: 5}
		require.Equal(t, http.StatusOK, try(auth, "right").Code)
	})
}

// TestSignInLimit covers 0041's address limit: ten attempts, then 429 with
// Retry-After before any store read, refilled at ten a minute, per address.
func TestSignInLimit(t *testing.T) {
	st := newFakeStore()
	c := newFakeClock()
	auth := signInAuth(st, c)
	const addr = "203.0.113.7"
	for _, wrap := range []func(http.HandlerFunc) http.HandlerFunc{auth.Basic, auth.BasicOrBearer} {
		for i := 0; i < signInBurst/2; i++ {
			rr, _ := signIn(auth, wrap, addr, "acct", "acct:nobody@example.com", basicHeader("nobody@example.com", "x"))
			require.NotEqual(t, http.StatusTooManyRequests, rr.Code, "within the burst")
		}
	}
	reads := st.reads
	rr, called := signIn(auth, auth.BasicOrBearer, addr, "acct", "acct:nobody@example.com", basicHeader("nobody@example.com", "x"))
	require.Equal(t, http.StatusTooManyRequests, rr.Code)
	require.False(t, called)
	assert.JSONEq(t, `{"error":"too many sign-in attempts"}`, rr.Body.String())
	assert.Equal(t, "6", rr.Header().Get("Retry-After"))
	assert.Equal(t, reads, st.reads, "no store read and no password check after the limit")

	other, _ := signIn(auth, auth.Basic, "203.0.113.8", "acct", "acct:other@example.com", basicHeader("other@example.com", "x"))
	assert.Equal(t, http.StatusUnauthorized, other.Code, "another address has its own bucket")

	c.add(signInRefill)
	rr, _ = signIn(auth, auth.Basic, addr, "acct", "acct:nobody@example.com", basicHeader("nobody@example.com", "x"))
	assert.NotEqual(t, http.StatusTooManyRequests, rr.Code, "refilled at ten a minute")
	rr, _ = signIn(auth, auth.Basic, addr, "acct", "acct:nobody@example.com", basicHeader("nobody@example.com", "x"))
	assert.Equal(t, http.StatusTooManyRequests, rr.Code)

	// A bearer takes nothing from the bucket.
	called = false
	r := ctxReq("acct", "acct", "")
	r.RemoteAddr = addr + ":1"
	r.Header.Set("authorization", "Bearer not-a-token")
	rec := httptest.NewRecorder()
	auth.BasicOrBearer(okHandler(&called)).ServeHTTP(rec, r)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestSignInLimiterForgets(t *testing.T) {
	c := newFakeClock()
	l := newSignInLimiter(c.now)
	for i := 0; i < signInMaxAddresses+5; i++ {
		ok, _ := l.take("addr-" + strconv.Itoa(i))
		require.True(t, ok)
	}
	assert.Equal(t, signInMaxAddresses, l.size(), "the oldest addresses go first")
	for i := 0; i < signInBurst; i++ {
		l.take("busy")
	}
	ok, wait := l.take("busy")
	require.False(t, ok)
	assert.Equal(t, signInRefill, wait)
	c.add(signInIdle)
	ok, _ = l.take("fresh")
	require.True(t, ok)
	assert.Equal(t, 1, l.size(), "idle addresses are dropped")
}

// TestIDMiddlewareBasicTakesTheUserFromTheEmail covers 0024: for a Basic
// request the user (and its account) comes from the pair's e-mail alone,
// never from the X-Blackbox-UserID header, the path or the query.
func TestIDMiddlewareBasicTakesTheUserFromTheEmail(t *testing.T) {
	st := newFakeStore()
	st.usersByEmail["member@example.com"] = &user.User{UserBase: user.UserBase{ID: "acctA:member@example.com", AccountID: "acctA"}, Email: "member@example.com"}
	id := NewID(IDConfig{BasicAuth: true, Store: st, Logger: testLogger()})
	seen := func(r *http.Request) (string, string) {
		var u, a string
		router := mux.NewRouter()
		router.Use(id.Middleware)
		router.HandleFunc("/api/v1/users/{userID}/token", func(w http.ResponseWriter, r *http.Request) {
			u, a = UserIDFromContext(r.Context()), AccountIDFromContext(r.Context())
		})
		router.ServeHTTP(httptest.NewRecorder(), r)
		return u, a
	}
	req := func(header, path, query string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+path+"/token"+query, nil)
		r.Header.Set("authorization", basicHeader("member@example.com", "pw"))
		if header != "" {
			r.Header.Set("X-Blackbox-UserID", header)
		}
		return r
	}
	for _, r := range []*http.Request{
		req("", "acctA:member@example.com", ""),
		req("acctB:admin@example.com", "acctA:member@example.com", ""),
		req("", "acctB:admin@example.com", ""),
		req("", "x", "?userID=acctB:admin@example.com"),
	} {
		u, a := seen(r)
		assert.Equal(t, "acctA:member@example.com", u)
		assert.Equal(t, "acctA", a)
	}
	r := req("acctB:admin@example.com", "acctB:admin@example.com", "")
	r.Header.Set("authorization", basicHeader("unknown@example.com", "pw"))
	u, _ := seen(r)
	assert.Empty(t, u, "an unknown e-mail names no user, whatever the header and path say")

	// A bearer request still reads the header.
	r = httptest.NewRequest(http.MethodPost, "/api/v1/users/p/token", nil)
	r.Header.Set("X-Blackbox-UserID", "from-header")
	u, _ = seen(r)
	assert.Equal(t, "from-header", u)
}

func TestLogNameCut(t *testing.T) {
	assert.Equal(t, "short@example.com", logName("short@example.com"))
	long := strings.Repeat("a", 700000)
	assert.Len(t, logName(long), maxLoggedName)
	multi := strings.Repeat("a", maxLoggedName-1) + "é"
	got := logName(multi)
	assert.LessOrEqual(t, len(got), maxLoggedName)
	assert.Equal(t, strings.Repeat("a", maxLoggedName-1), got, "cut on a rune boundary")
}
