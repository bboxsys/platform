package admin

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logentry"
)

// levelsOf counts the lines with the message by their level.
func levelsOf(logs *logCapture, message string) map[string]int {
	levels := map[string]int{}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	for _, raw := range logs.entries {
		var e logentry.LogEntry
		if json.Unmarshal([]byte(raw), &e) == nil && e.Message == message {
			levels[e.Level]++
		}
	}
	return levels
}

// The routes that take no bearer say why they refuse. Past a hundred a minute
// of one address those lines are at debug, whatever the route.
func TestTheLinesOfRefusedPairingsAreBounded(t *testing.T) {
	routes := map[string]string{ // and the line of a refusal
		"/api/v1/agents/pair":     "agent pairing",
		"/api/v1/agents/signin":   "agent sign-in",
		"/api/v1/agents/renew":    "agent renewal",
		"/api/v1/nodes/pair":      "node pairing",
		"/api/v1/services/pair":   "service pairing",
		"/api/v1/services/signin": "service sign-in",
		"/api/v1/services/renew":  "service renewal",
	}
	f := newProcessFixture(t)
	require.NoError(t, f.as.EnableNodes())
	f.as.Logger.AttachPublisher(f.logs, "admin_server", 1_000_000)
	ask := func(route string) {
		body := map[string]any{"token": "x", "hostname": "h", "host_id": "h"}
		switch route {
		case "/api/v1/agents/signin", "/api/v1/services/signin":
			body = map[string]any{"kind": "x", "credential": "x"}
		case "/api/v1/agents/renew", "/api/v1/services/renew":
			body = map[string]any{"public_key": "x", "issued_at": 1, "nonce": "x", "signature": "x"}
		}
		require.Equal(t, http.StatusUnauthorized, f.do(t, "", f.adminAccount, "POST", route, body).status, route)
	}
	for route, line := range routes {
		ask(route)
		require.Eventually(t, func() bool { return levelsOf(f.logs, line)["info"] == 1 }, 10*time.Second, 5*time.Millisecond, route)
	}
	for range 100 - len(routes) {
		ask("/api/v1/agents/pair")
	}
	for range 2 {
		for route := range routes {
			ask(route)
		}
	}
	for route, line := range routes {
		want := map[string]int{"info": 1, "debug": 2}
		if route == "/api/v1/agents/pair" {
			want["info"] = 101 - len(routes)
		}
		assert.Eventually(t, func() bool {
			got := levelsOf(f.logs, line)
			return got["info"] == want["info"] && got["debug"] == want["debug"]
		}, 10*time.Second, 5*time.Millisecond, "%s: %v", route, want)
	}
}

// A sign-in, a pairing or a renewal nobody can judge now is answered 503 to
// whoever asks, and a callback with a state nobody began 400: their lines are
// bounded as a refusal's.
func TestTheLinesOfSignInsNobodyCanJudgeAreBounded(t *testing.T) {
	f := newProcessFixture(t)
	f.as.SetSignInVerifier(verifierFunc(func(string) (string, string, error) { return "", "", ErrSignInUnavailable }))
	f.as.oauthConfig = &OAuthConfig{Enabled: true, GoogleClientID: "google-client", GoogleClientSecret: "google-secret", RedirectURI: "https://console.example.com/oauth/callback"}
	f.asAfterAStart()
	f.as.Logger.AttachPublisher(f.logs, "admin_server", 1_000_000)
	routes := []struct {
		route, line, level string
		status             int
		body               map[string]any
	}{
		{"/api/v1/agents/signin", "agent sign-in", "info", http.StatusServiceUnavailable, map[string]any{"kind": "kubernetes", "credential": "x"}},
		{"/api/v1/services/signin", "service sign-in", "info", http.StatusServiceUnavailable, map[string]any{"kind": "kubernetes", "credential": "x"}},
		{"/api/v1/services/pair", "service pairing", "info", http.StatusServiceUnavailable, map[string]any{"token": "x", "hostname": "h"}},
		{"/api/v1/services/renew", "service renewal", "info", http.StatusServiceUnavailable, map[string]any{"public_key": "x"}},
		{"/api/v1/oauth/google/callback", "oauth(google) callback", "error", http.StatusBadRequest, map[string]any{"code": "x", "state": "x"}},
	}
	ask := func() {
		for _, c := range routes {
			require.Equal(t, c.status, f.do(t, "", f.adminAccount, "POST", c.route, c.body).status, c.route)
		}
	}
	ask()
	for range 100 - len(routes) {
		require.Equal(t, http.StatusUnauthorized, f.do(t, "", f.adminAccount, "POST", "/api/v1/agents/pair", map[string]any{"token": "x", "hostname": "h", "host_id": "h"}).status)
	}
	ask()
	ask()
	for _, c := range routes {
		assert.Eventually(t, func() bool {
			got := levelsOf(f.logs, c.line)
			return got[c.level] == 1 && got["debug"] == 2
		}, 10*time.Second, 5*time.Millisecond, c.route)
	}
	assert.Eventually(t, func() bool {
		got := levelsOf(f.logs, "http request")
		return got["info"] == 100 && got["debug"] == 2*len(routes)
	}, 10*time.Second, 5*time.Millisecond)
}

// A process that asks who its callers are is counted once a minute
// (identities resolved), so a question answered has its own line at debug.
func TestAQuestionOfWhoACallerIsIsWrittenAtDebug(t *testing.T) {
	f := newResolveFixture(t)
	f.as.Logger.AttachPublisher(f.logs, "admin_server", 1_000_000)
	for range 3 {
		f.answer(t, client.ResolveRequest{AccountID: f.tenant, PublicKeys: []string{f.member.user.PublicKey}})
	}
	require.Equal(t, http.StatusBadRequest, f.resolve(t, map[string]any{}).status)
	assert.Eventually(t, func() bool {
		got := levelsOf(f.logs, "http request")
		return got["debug"] == 3 && got["info"] == 1
	}, 10*time.Second, 5*time.Millisecond)
}
