package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseToken(t *testing.T) {
	tok := NewToken("https://admin.example.com", "ACCOUNT", "c2VjcmV0")
	u, a, s, err := ParseToken(tok)
	if err != nil || u != "https://admin.example.com" || a != "ACCOUNT" || s != "c2VjcmV0" {
		t.Fatalf("%q %q %q %v", u, a, s, err)
	}
	if _, _, _, err := ParseToken("  " + tok + "\n"); err != nil {
		t.Fatalf("surrounding space: %v", err)
	}
	noSecret, _ := json.Marshal(map[string]string{"u": "https://a.example.com", "a": "A"})
	for _, bad := range []string{
		"", "bbp1.abc", TokenPrefix + "!!!", TokenPrefix + base64.RawURLEncoding.EncodeToString([]byte("{")),
		TokenPrefix + base64.RawURLEncoding.EncodeToString(noSecret),
	} {
		_, _, _, err := ParseToken(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			continue
		}
		if rest := strings.TrimPrefix(bad, TokenPrefix); rest != "" && strings.Contains(err.Error(), rest) {
			t.Errorf("the error quotes the token: %v", err)
		}
	}
}

func TestPair(t *testing.T) {
	var answer Config
	answer = Config{Name: "edge-1", AccountID: "NODES", JWT: "jwt", Seed: "SU", LeafURLs: []string{"tls://hub.example.com:443"}, JWTExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
	status := http.StatusOK
	var gotBody map[string]string
	var gotAccount string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/nodes/pair" {
			http.NotFound(w, r)
			return
		}
		gotAccount = r.Header.Get("X-Blackbox-AccountID")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"error":"pairing token not valid"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer srv.Close()
	token := NewToken(srv.URL+"/", "NODES", "the-secret-part")

	c, err := Pair(context.Background(), token, "edge-1.example.com", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "edge-1" || c.JWT != "jwt" || !c.JWTExpiresAt.Equal(answer.JWTExpiresAt) || len(c.LeafURLs) != 1 {
		t.Fatalf("%+v", c)
	}
	if gotAccount != "NODES" || gotBody["token"] != token || gotBody["hostname"] != "edge-1.example.com" {
		t.Fatalf("request: %q %v", gotAccount, gotBody)
	}

	// A refusal names the status and the server's message, never the token.
	status = http.StatusUnauthorized
	_, err = Pair(context.Background(), token, "", srv.Client())
	if err == nil || !strings.Contains(err.Error(), "401 pairing token not valid") || strings.Contains(err.Error(), "the-secret-part") || strings.Contains(err.Error(), token) {
		t.Fatalf("refusal: %v", err)
	}

	// An answer without a configuration.
	status = http.StatusOK
	answer = Config{Name: "edge-1"}
	if _, err := Pair(context.Background(), token, "", srv.Client()); err == nil {
		t.Fatal("an incomplete answer was accepted")
	}

	// Plain HTTP, and an unreachable server, are refused without the token.
	for _, tok := range []string{NewToken("http://admin.example.com", "NODES", "the-secret-part"), NewToken("", "NODES", "the-secret-part")} {
		if _, err := Pair(context.Background(), tok, "", nil); err == nil || strings.Contains(err.Error(), "the-secret-part") {
			t.Fatalf("no https: %v", err)
		}
	}
	srv.Close()
	_, err = Pair(context.Background(), token, "", &http.Client{Timeout: time.Second})
	if err == nil || strings.Contains(err.Error(), "the-secret-part") || strings.Contains(err.Error(), token) {
		t.Fatalf("unreachable: %v", err)
	}
}
