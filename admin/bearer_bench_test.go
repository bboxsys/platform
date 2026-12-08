package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/user"
)

// BenchmarkBearerCheck measures what the bearer check costs per request on
// a scratch store: the check of v0.38.0 (no Identities) against the one
// that asks the store, for a user, an agent and a service (the store finds
// them in that order), with an account of the lab's size and a larger one.
func BenchmarkBearerCheck(b *testing.B) {
	for _, size := range []struct {
		name                    string
		users, agents, services int
	}{{"lab", 5, 10, 8}, {"large", 200, 200, 50}} {
		as := newTestAdminServer(b, b.TempDir()+"/admin.db")
		tenant := makeAccount(b, as, "bench")
		st := as.Store()
		var u *user.User
		var a *user.Agent
		var s *user.Service
		var err error
		for i := 0; i < size.users; i++ {
			if u, err = st.NewUser(&user.UserConfig{Email: fmt.Sprintf("u%d@example.com", i), AccountID: tenant}); err != nil {
				b.Fatal(err)
			}
		}
		for i := 0; i < size.agents; i++ {
			if a, err = st.NewAgent(&user.UserConfig{AccountID: tenant, HostID: fmt.Sprintf("h%d", i), Hostname: fmt.Sprintf("h%d.example.com", i)}); err != nil {
				b.Fatal(err)
			}
		}
		for i := 0; i < size.services; i++ {
			if s, err = st.NewService(&user.UserConfig{AccountID: tenant, Name: fmt.Sprintf("s%d", i)}); err != nil {
				b.Fatal(err)
			}
		}
		kp, err := st.GetAccountKeyPair(tenant)
		if err != nil {
			b.Fatal(err)
		}
		mint := func(base *user.UserBase) string {
			tok, err := base.MintToken(kp, 3600e9)
			if err != nil {
				b.Fatal(err)
			}
			return tok
		}
		withIdentities := NewAuth(AuthConfig{Store: st, Logger: as.Logger, TrustedAccounts: []string{tenant}})
		without := NewAuth(AuthConfig{Logger: as.Logger, TrustedAccounts: []string{tenant}})
		id := NewID(IDConfig{Logger: as.Logger})
		ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
		run := func(b *testing.B, auth *Auth, token string) {
			h := id.Middleware(auth.Bearer(ok))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r := httptest.NewRequest(http.MethodGet, "/api/v1/roles", nil)
				r.Header.Set("X-Blackbox-AccountID", tenant)
				r.Header.Set("Authorization", "Bearer "+token)
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, r)
				if rr.Code != http.StatusOK {
					b.Fatalf("status %d", rr.Code)
				}
			}
		}
		b.Run(size.name+"/no-identities", func(b *testing.B) { run(b, without, mint(&u.UserBase)) })
		b.Run(size.name+"/user", func(b *testing.B) { run(b, withIdentities, mint(&u.UserBase)) })
		b.Run(size.name+"/agent", func(b *testing.B) { run(b, withIdentities, mint(&a.UserBase)) })
		b.Run(size.name+"/service", func(b *testing.B) { run(b, withIdentities, mint(&s.UserBase)) })
		as.Close()
	}
}
