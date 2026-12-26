package instance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGatewayDefaultTakesItsTypeFromMore: a default alias the host names
// without a type (a remote gateway's ai.gateway_alias) has the type the
// gateway's own listing gives it, so a chat alias is called on
// /v1/chat/completions; Offered wins over More, and an alias neither
// names is a messages alias, as before.
func TestGatewayDefaultTakesItsTypeFromMore(t *testing.T) {
	token := func(context.Context) (string, error) { return "t", nil }
	more := func() []GatewayAlias {
		return []GatewayAlias{{Name: "claude", Type: GatewayMessages}, {Name: "qwen", Type: GatewayChat}, {Name: "embed", Type: "embedding"}}
	}
	tests := []struct {
		name    string
		gw      ModelGateway
		want    []GatewayAlias
		wantErr bool
	}{
		{
			name: "a chat alias of More",
			gw:   ModelGateway{URL: "https://g.example.com/v1", Token: token, Alias: "qwen", More: more},
			want: []GatewayAlias{{Name: "qwen", Type: GatewayChat}, {Name: "claude", Type: GatewayMessages}},
		},
		{
			name: "Offered before More",
			gw: ModelGateway{URL: "https://g.example.com/v1", Token: token, Alias: "qwen", More: more,
				Offered: []GatewayAlias{{Name: "qwen", Type: GatewayMessages}}},
			want: []GatewayAlias{{Name: "qwen", Type: GatewayMessages}, {Name: "claude", Type: GatewayMessages}},
		},
		{
			name: "named by neither",
			gw:   ModelGateway{URL: "https://g.example.com/v1", Token: token, Alias: "gone", More: more},
			want: []GatewayAlias{{Name: "gone", Type: GatewayMessages}, {Name: "claude", Type: GatewayMessages}, {Name: "qwen", Type: GatewayChat}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.gw.offered())
			assert.Equal(t, tt.want[0], tt.gw.legacyAlias())
		})
	}
}

// TestInstanceStartsWithNoAliasYet: a gateway that is all there is
// (OfferCredentials off), with no default named and a More that answers
// nothing yet, as a remote gateway that cannot be reached at the start
// does, starts an instance and offers no model; it used to panic.
func TestInstanceStartsWithNoAliasYet(t *testing.T) {
	gw := &ModelGateway{
		URL:   "https://gateway.example.com/v1",
		Token: func(context.Context) (string, error) { return "t", nil },
		More:  func() []GatewayAlias { return nil },
	}
	inst, err := New(Options{Name: "gw_none_yet", Dir: t.TempDir(), ModelGateway: gw})
	require.NoError(t, err)
	t.Cleanup(func() { inst.Close() })

	_, err = inst.Options().Credentials.Model(context.Background(), "A", "U", "")
	assert.ErrorIs(t, err, ai.ErrNoCredential)
}

// TestGatewayTurnsFollowNoRedirect: a gateway that answers a model call
// with a redirect gets no second request, at the place it names or
// anywhere: the prompt and the caller headers go to the configured URL
// alone.
func TestGatewayTurnsFollowNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	var asked atomic.Int32
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(gwSrv.Close)

	for _, typ := range []string{GatewayMessages, GatewayChat} {
		t.Run(typ, func(t *testing.T) {
			gw := &ModelGateway{
				URL:         gwSrv.URL + "/v1",
				Token:       func(context.Context) (string, error) { return "t", nil },
				Offered:     []GatewayAlias{{Name: "m", Type: typ}},
				Remote:      true,
				Attribution: true,
			}
			p, err := gw.factory("", false, nil)(ai.Credential{Model: "m"})
			require.NoError(t, err)
			ctx := ai.WithCaller(context.Background(), ai.Caller{AccountID: "A", UserID: "U"})
			_, err = p.Turn(ctx, ai.TurnInput{Messages: []ai.Message{p.UserMessage("hello")}}, nil)
			require.Error(t, err)
			assert.Positive(t, asked.Load())
			assert.Zero(t, elsewhere.Load(), "the redirect is not followed")
		})
	}
}
