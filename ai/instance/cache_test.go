package instance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstanceCachesTheConversation: with CacheConversation, the
// Anthropic providers an instance builds, its default factory's and the
// model gateway's, send the top-level cache_control; without it neither
// does.
func TestInstanceCachesTheConversation(t *testing.T) {
	bodies := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"made-up"}}`))
	}))
	t.Cleanup(srv.Close)
	in := ai.TurnInput{System: "be brief"}
	sent := func(p ai.Provider) map[string]any {
		t.Helper()
		in.Messages = []ai.Message{p.UserMessage("hi")}
		_, _ = p.Turn(context.Background(), in, nil)
		select {
		case b := <-bodies:
			return b
		default:
			t.Fatal("the provider sent nothing")
			return nil
		}
	}
	token := func(context.Context) (string, error) { return "t", nil }
	for _, cache := range []bool{false, true} {
		inst, err := New(Options{Name: "cache_test", Dir: t.TempDir(), Credentials: ai.StaticCredentials{}, CacheConversation: cache})
		require.NoError(t, err)
		p, err := inst.providers[ai.ProviderAnthropic](ai.Credential{Bearer: "k", Endpoint: srv.URL, Model: "claude-sonnet-5-5"})
		require.NoError(t, err)
		body := sent(p)
		_, ok := body["cache_control"]
		assert.Equal(t, cache, ok, "default factory, CacheConversation %v", cache)
		inst.Close()

		gw := &ModelGateway{URL: srv.URL + "/v1", Alias: "claude", Token: token}
		p, err = gw.factory("", cache, nil)(ai.Credential{Model: "claude"})
		require.NoError(t, err)
		body = sent(p)
		_, ok = body["cache_control"]
		assert.Equal(t, cache, ok, "gateway factory, CacheConversation %v", cache)
	}
}
