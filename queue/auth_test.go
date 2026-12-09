package queue

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// identities is an identity store of one account.
type identities struct {
	mu    sync.Mutex
	users map[string]*user.User
}

func (ids *identities) GetUserByPublicKey(_, publicKey string) (*user.User, error) {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	u, ok := ids.users[publicKey]
	if !ok {
		return nil, errors.New("not found")
	}
	c := *u
	return &c, nil
}

func (ids *identities) revoke(publicKey string, at int64) {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	ids.users[publicKey].TokensValidAfter = at
}

// token signs a JWT for subject with the account's key, issued now;
// expires zero is a token without an expiry.
func token(t *testing.T, account nkeys.KeyPair, subject string, expires time.Time) string {
	t.Helper()
	claims := jwt.NewUserClaims(subject)
	if !expires.IsZero() {
		claims.Expires = expires.Unix()
	}
	tok, err := claims.Encode(account)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestQueueRoutesFollowRevocation (0124): a QueueServer built with
// WithIdentities keeps that Auth when Start mounts its routes, so the queue
// API refuses a token issued before its identity's sessions were revoked,
// a token without an expiry and a token whose identity is not on record;
// and an account trusted through Auth before Start stays trusted.
func TestQueueRoutesFollowRevocation(t *testing.T) {
	account, _ := nkeys.CreateAccount()
	accountID, _ := account.PublicKey()
	other, _ := nkeys.CreateAccount()
	otherID, _ := other.PublicKey()
	member, _ := nkeys.CreateUser()
	memberKey, _ := member.PublicKey()
	stranger, _ := nkeys.CreateUser()
	strangerKey, _ := stranger.PublicKey()
	ids := &identities{users: map[string]*user.User{memberKey: {UserBase: user.UserBase{PublicKey: memberKey}}}}
	certPEM, keyPEM, err := pki.NewCertificateAndPrivateKeyPEM(&pki.CertificateOptions{
		CommonName: "localhost", Org: "test", SANS: []string{"localhost"}, IsSelfSigned: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	qs, err := NewQueueServer(&server.ServerOptions{
		Application:     "platform",
		Component:       "queue_test",
		Certificate:     certPEM,
		PrivateKey:      keyPEM,
		CA:              certPEM,
		TrustedAccounts: []string{accountID},
		Metadata:        map[string]interface{}{"storeLocation": filepath.Join(t.TempDir(), "queue.db")},
	}, WithIdentities(ids))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { qs.st.Close() })
	qs.Auth().AddTrustedAccount(otherID)

	ns, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(ns.Shutdown)
	nc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	mc, err := messenger.NewClientFromConn(nc, "platform", "queue_test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mc.Close)
	qs.MessengerClient = mc
	qs.AddHandlers()
	t.Cleanup(qs.queue.Stop)

	call := func(account, bearer string) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/noop", nil)
		r.Header.Set("X-Blackbox-AccountID", account)
		r.Header.Set("Authorization", "Bearer "+bearer)
		rr := httptest.NewRecorder()
		qs.Router.ServeHTTP(rr, r)
		return rr.Code
	}

	good := token(t, account, memberKey, time.Now().Add(time.Hour))
	if got := call(accountID, good); got != http.StatusOK {
		t.Fatalf("a token on record: %d, want 200", got)
	}
	if got := call(accountID, token(t, account, memberKey, time.Time{})); got != http.StatusUnauthorized {
		t.Errorf("a token without an expiry: %d, want 401", got)
	}
	if got := call(accountID, token(t, account, strangerKey, time.Now().Add(time.Hour))); got != http.StatusUnauthorized {
		t.Errorf("a token whose identity is not on record: %d, want 401", got)
	}
	if got := call(otherID, token(t, other, memberKey, time.Now().Add(time.Hour))); got != http.StatusOK {
		t.Errorf("an account trusted through Auth before Start: %d, want 200", got)
	}

	// The sessions are revoked from the next second on, after good was
	// issued.
	revokedAt := time.Now().Unix() + 1
	ids.revoke(memberKey, revokedAt)
	if got := call(accountID, good); got != http.StatusUnauthorized {
		t.Fatalf("a token issued before its identity's sessions were revoked: %d, want 401", got)
	}
	for _, path := range []string{"/api/v1/queue", "/api/v1/queue/some-id"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Blackbox-AccountID", accountID)
		r.Header.Set("Authorization", "Bearer "+good)
		rr := httptest.NewRecorder()
		qs.Router.ServeHTTP(rr, r)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with the revoked token: %d, want 401", path, rr.Code)
		}
	}
	for time.Now().Unix() < revokedAt {
		time.Sleep(50 * time.Millisecond)
	}
	later := token(t, account, memberKey, time.Now().Add(time.Hour))
	if got := call(accountID, later); got != http.StatusOK {
		t.Errorf("a token issued after the revocation: %d, want 200", got)
	}
}
