package installation

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func quickSession(t *testing.T) {
	old := sessionRetry
	sessionRetry = 10 * time.Millisecond
	t.Cleanup(func() { sessionRetry = old })
}

func TestASessionPastHalfItsLifeRenewsAtOnce(t *testing.T) {
	f := newFakeAdmin(t)
	log, said := newLines(t)
	for name, c := range map[string]struct {
		creds client.ServiceCredentials
		at    int
	}{
		"fresh":   {f.credentials(24 * time.Hour), 0},
		"expired": {f.credentials(-time.Hour), 1},
	} {
		f.set(func() { f.requests = nil })
		var kept atomic.Value
		s := NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: c.creds, Log: log,
			Renewed: func(service, account, jwt string, expires time.Time) { kept.Store(service + " " + account + " " + jwt) }})
		if c.at == 0 {
			time.Sleep(50 * time.Millisecond)
			assert.Zero(t, f.asked(renewPath), name)
			token, err := s.Token()
			require.NoError(t, err)
			assert.Equal(t, c.creds.JWT, token)
		} else {
			_, _ = s.Token()
			require.Eventually(t, func() bool { return kept.Load() != nil }, 5*time.Second, time.Millisecond, name)
			token, err := s.Token()
			require.NoError(t, err)
			assert.Equal(t, "library "+f.id+" "+token, kept.Load())
			assert.Equal(t, token, s.Credentials().JWT)
			assert.Equal(t, f.service.Seed, s.Credentials().Seed)
		}
		s.Close()
		s.Close()
	}
	assert.NotContains(t, said.all(), f.service.Seed)
}

func TestASessionOutlivesAnAdminServerThatIsAway(t *testing.T) {
	quickSession(t)
	f := newFakeAdmin(t)
	log, said := newLines(t)
	var refused atomic.Int32
	f.set(func() { f.always = http.StatusServiceUnavailable })
	s := NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: f.credentials(-time.Hour), Log: log,
		Refused: func(string) { refused.Add(1) }})
	defer s.Close()
	_, err := s.Token()
	assert.Error(t, err, "an expired JWT is no bearer")
	require.Eventually(t, func() bool { return f.asked(renewPath) >= 5 }, 5*time.Second, time.Millisecond)
	assert.Zero(t, refused.Load(), "an admin server that is away refuses nobody")
	assert.Equal(t, 1, said.count(`"outcome":"failed"`), "said once")
	f.set(func() { f.always = 0 })
	require.Eventually(t, func() bool { _, err := s.Token(); return err == nil }, 5*time.Second, time.Millisecond)
}

func TestARefusedSessionSaysSoOnce(t *testing.T) {
	quickSession(t)
	f := newFakeAdmin(t)
	f.set(func() { f.always = http.StatusUnauthorized })
	refused := make(chan string, 8)
	var s *Session
	ready := make(chan struct{})
	s = NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: f.credentials(-time.Hour),
		Refused: func(service string) {
			<-ready
			// What a process does with it: close, from within the call.
			require.Eventually(t, func() bool { return f.asked(renewPath) >= 4 }, 5*time.Second, time.Millisecond)
			s.Close()
			refused <- service
		}})
	close(ready)
	select {
	case service := <-refused:
		assert.Equal(t, "library", service)
	case <-time.After(10 * time.Second):
		t.Fatal("not said")
	}
	asked := f.asked(renewPath)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, asked, f.asked(renewPath), "a closed session asks nothing")
	assert.Empty(t, refused)
}

func TestACloseEndsARenewalInProgress(t *testing.T) {
	f := newFakeAdmin(t)
	f.mu.Lock() // the admin server hangs
	s := NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: f.credentials(-time.Hour)})
	time.Sleep(50 * time.Millisecond)
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("Close waits for an admin server that does not answer")
	}
	f.mu.Unlock()
}

func TestARenewalWithACertificateRenewsTheSessionToo(t *testing.T) {
	f := newFakeAdmin(t)
	first := f.credentials(12 * time.Hour)
	s := NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: first})
	got, err := s.RenewCertificate(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "a certificate", got.Certificate)
	token, err := s.Token()
	require.NoError(t, err)
	assert.Equal(t, got.JWT, token)
	s.Close()
	_, err = s.RenewCertificate(t.Context())
	assert.Error(t, err)
}

// An answer that names another identity is not this session's.
func TestASessionTakesNoOtherIdentity(t *testing.T) {
	f, stranger := newFakeAdmin(t), newFakeAdmin(t)
	creds := f.credentials(12 * time.Hour)
	s := NewSession(SessionOptions{AdminURL: f.URL, Client: f.Client(), Credentials: creds})
	defer s.Close()
	f.set(func() { f.service = stranger.service })
	_, err := s.RenewCertificate(t.Context())
	assert.ErrorIs(t, err, ErrUnavailable)
	assert.Equal(t, creds.JWT, s.Credentials().JWT)
}
