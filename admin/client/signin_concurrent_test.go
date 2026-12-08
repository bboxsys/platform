package client

import (
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
)

// slowStore is a concurrency-safe IdentityStore whose password check takes
// a while, as bcrypt at cost 12 does (about a third of a second).
type slowStore struct {
	mu         sync.Mutex
	activities map[string]user.Activity
	checks     atomic.Int64
	delay      time.Duration
}

func (s *slowStore) GetUserByEmail(string) (*user.User, string, error) {
	return nil, "", assertErr("unused")
}
func (s *slowStore) GetUserByPublicKey(string, string) (*user.User, error) {
	return nil, assertErr("unused")
}
func (s *slowStore) GetActivity(accountID, id string) (user.Activity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.activities[key(accountID, id)]
	if !ok {
		return user.Activity{}, assertErr("activity not found")
	}
	return a, nil
}
func (s *slowStore) UpdateActivity(string, user.Activity) error { return nil }
func (s *slowStore) PutActivity(accountID string, a user.Activity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activities[key(accountID, a.ID)] = a
	return nil
}
func (s *slowStore) ValidateUserPassword(string, string, string) (bool, error) {
	s.checks.Add(1)
	time.Sleep(s.delay)
	return false, nil
}

// TestLockoutUnderConcurrentTries: twenty wrong passwords for one user sent
// together, each from its own address, get no more than LoginFailureLimit
// password checks; the others find the lock.
func TestLockoutUnderConcurrentTries(t *testing.T) {
	const acct, uid = "acct", "acct:someone@example.com"
	st := &slowStore{activities: map[string]user.Activity{}, delay: 300 * time.Millisecond}
	auth := NewAuth(AuthConfig{BasicAuth: true, Store: st, Logger: testLogger()})

	const n = 20
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr, _ := signIn(auth, auth.Basic, "198.51.100."+strconv.Itoa(i+1), acct, uid, basicHeader("someone@example.com", "guess-"+strconv.Itoa(i)))
			codes[i] = rr.Code
		}(i)
	}
	wg.Wait()
	unauthorized, locked := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusUnauthorized:
			unauthorized++
		case http.StatusForbidden:
			locked++
		}
	}
	t.Logf("password checks %d, 401s %d, 403s %d of %d tries", st.checks.Load(), unauthorized, locked, n)
	assert.LessOrEqual(t, st.checks.Load(), int64(LoginFailureLimit),
		"no more than LoginFailureLimit passwords are checked before the lock holds")
	assert.Equal(t, LoginFailureLimit, unauthorized)
	assert.Equal(t, n-LoginFailureLimit, locked, "the other tries find the lock")
}

// TestACountAtTheLimitWithoutItsLockDoesNotWait: an activity whose count
// reached the limit without its lock (a write that failed) does not make a
// try wait for a check that is not running: the try is checked, and its
// failure sets the lock.
func TestACountAtTheLimitWithoutItsLockDoesNotWait(t *testing.T) {
	const acct, uid = "acct", "acct:someone@example.com"
	st := &slowStore{activities: map[string]user.Activity{}}
	now := time.Now()
	st.activities[key(acct, uid)] = user.Activity{ID: uid, FailedLoginCount: LoginFailureLimit, FirstFailedLogin: now.Add(-time.Minute)}
	auth := NewAuth(AuthConfig{BasicAuth: true, Store: st, Logger: testLogger()})

	done := make(chan int, 1)
	go func() {
		rr, _ := signIn(auth, auth.Basic, "198.51.100.1", acct, uid, basicHeader("someone@example.com", "guess"))
		done <- rr.Code
	}()
	select {
	case code := <-done:
		assert.Equal(t, http.StatusUnauthorized, code)
	case <-time.After(5 * time.Second):
		t.Fatal("the try waited for a check that was not running")
	}
	assert.Equal(t, int64(1), st.checks.Load())
	a, err := st.GetActivity(acct, uid)
	assert.NoError(t, err)
	assert.True(t, a.Locked, "the failure sets the lock")
}
