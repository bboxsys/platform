package docsite

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
	"golang.org/x/crypto/bcrypt"
)

// TestMain hashes the tests' passwords at bcrypt.MinCost.
func TestMain(m *testing.M) {
	user.PasswordHashCost = bcrypt.MinCost
	os.Exit(m.Run())
}

// subjectOf returns the user a token minted in a test was issued to, and
// its issue time.
func subjectOf(t *testing.T, account, token string) (*user.User, int64) {
	t.Helper()
	claims, err := user.DecodeUserClaims(token)
	if err != nil {
		t.Fatal(err)
	}
	u := minted[account+"/"+claims.Subject]
	if u == nil {
		t.Fatal("not minted")
	}
	return u, claims.IssuedAt
}

func postSession(h http.Handler, token string) int {
	req := httptest.NewRequest(http.MethodPost, "/docs/_session", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func getWith(h http.Handler, cookie *http.Cookie, path string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// TestHandlerFollowsRevocation (0124): with Users, the default Validate
// refuses a token without an expiry, one whose identity is gone and one
// issued before the identity's TokensValidAfter, and a session opened
// before a revocation ends at the next request.
func TestHandlerFollowsRevocation(t *testing.T) {
	acct, account := newAccount(t)
	h := newTestHandler(t, trust{account: true}, nil)

	if code := postSession(h, mintToken(t, acct, nil, 0)); code != http.StatusUnauthorized {
		t.Errorf("a token without an expiry: %d", code)
	}
	gone := mintToken(t, acct, nil, time.Hour)
	u, _ := subjectOf(t, account, gone)
	delete(minted, account+"/"+u.PublicKey)
	if code := postSession(h, gone); code != http.StatusUnauthorized {
		t.Errorf("an identity not on record: %d", code)
	}

	token := mintToken(t, acct, nil, time.Hour)
	u, iat := subjectOf(t, account, token)
	u.TokensValidAfter = iat // issued at the not-before stands
	cookie := openSession(t, h, token, account)
	if code := getWith(h, cookie, "/docs/"); code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}

	// The identity's sessions are revoked: the next page goes to the
	// gate, the session is gone, and the token opens no other.
	u.TokensValidAfter = iat + 1
	if code := getWith(h, cookie, "/docs/"); code != http.StatusFound {
		t.Errorf("page after the revocation: %d", code)
	}
	if code := getWith(h, cookie, "/docs/_astro/app.abc123.js"); code != http.StatusUnauthorized {
		t.Errorf("asset after the revocation: %d", code)
	}
	if code := getWith(h, cookie, "/docs/_session"); code != http.StatusUnauthorized {
		t.Errorf("probe after the revocation: %d", code)
	}
	u.TokensValidAfter = iat
	if code := getWith(h, cookie, "/docs/"); code == http.StatusOK {
		t.Error("an ended session does not come back")
	}
	u.TokensValidAfter = iat + 1
	if code := postSession(h, token); code != http.StatusUnauthorized {
		t.Errorf("a token issued before the revocation: %d", code)
	}

	// A deleted identity ends its session too.
	other := mintToken(t, acct, nil, time.Hour)
	ou, _ := subjectOf(t, account, other)
	cookie = openSession(t, h, other, account)
	delete(minted, account+"/"+ou.PublicKey)
	if code := getWith(h, cookie, "/docs/"); code != http.StatusFound {
		t.Errorf("page after the deletion: %d", code)
	}
}

// TestCustomValidateSessionEndsWithRevocation: with a Validate of its
// own that sets no issue time, a session starts when it is established,
// and a revocation after that ends it.
func TestCustomValidateSessionEndsWithRevocation(t *testing.T) {
	acct, account := newAccount(t)
	token := mintToken(t, acct, nil, time.Hour)
	u, _ := subjectOf(t, account, token)
	site, err := Load(fixtureFS(), Options{Project: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	h, err := Handler(site, HandlerOptions{
		Prefix: "/docs",
		Users:  minted,
		Validate: func(*http.Request, string) (*Identity, error) {
			return &Identity{AccountID: account, UserID: u.PublicKey}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	u.TokensValidAfter = time.Now().Unix()
	cookie := openSession(t, h, token, "")
	if code := getWith(h, cookie, "/docs/"); code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}
	u.TokensValidAfter = time.Now().Add(time.Second).Unix()
	if code := getWith(h, cookie, "/docs/"); code != http.StatusUnauthorized {
		t.Errorf("page after the revocation: %d", code)
	}
}
