package gateway

import (
	"net/http"
	"testing"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The gateway takes the tokens made for it, by the kind it is published
// under, on its own routes and a host's, and none made for another service. A
// user's whole token is refused only when the host says so; a gateway key and
// a machine's token never for that.
func TestTheGatewayTakesTheTokensMadeForItAlone(t *testing.T) {
	for _, required := range []bool{false, true} {
		told := 0
		f := newFixture(t, func(o *Options) { o.RequireBoundTokens, o.UnboundToken = required, func() { told++ } })
		f.gw.HandleCaller(http.MethodGet, "/export/v1/state", func(w http.ResponseWriter, _ *http.Request, _ Caller) { w.WriteHeader(http.StatusOK) })
		bound := func(id identity, audience string) identity {
			t.Helper()
			base := user.UserBase{PublicKey: id.key}
			token, err := base.MintBoundToken(f.home.kp, audience, time.Now().Add(time.Minute))
			require.NoError(t, err)
			id.token = token
			return id
		}
		key := f.createKey(t, bound(f.user, EndpointKind), "laptop", 0)
		whole := http.StatusOK
		if required {
			whole = http.StatusForbidden
		}
		for _, path := range []string{"/v1/models", "/export/v1/state"} {
			for _, c := range []struct {
				name string
				id   identity
				want int
			}{
				{"a user, for it", bound(f.user, EndpointKind), http.StatusOK},
				{"a user, for another", bound(f.user, "library_service"), http.StatusUnauthorized},
				{"an agent, for it", bound(f.agent, EndpointKind), http.StatusOK},
				{"an agent, for another", bound(f.agent, "library_service"), http.StatusUnauthorized},
				{"an agent, whole", f.agent, http.StatusOK},
				{"a gateway key", asKey(key.Key), http.StatusOK},
				{"a user, whole", f.user, whole},
			} {
				assert.Equal(t, c.want, f.do(t, c.id, http.MethodGet, path, nil, false).status, "%s at %s, required %v", c.name, path, required)
			}
		}
		assert.Equal(t, 2, told, "of a user's whole token alone")
	}
}

// An API key that names services is good at the gateway when it is one of
// them, by the name a token made for it has, on its own routes and a host's.
func TestTheGatewayTakesTheAPIKeysThatNameIt(t *testing.T) {
	keys := map[string]admin.APIKey{}
	f := newFixture(t, func(o *Options) { o.IdentityStore = apiKeys{o.IdentityStore.(*identities), keys} })
	f.gw.HandleCaller(http.MethodGet, "/export/v1/state", func(w http.ResponseWriter, _ *http.Request, _ Caller) { w.WriteHeader(http.StatusOK) })
	for name, services := range map[string][]string{"bbk_everywhere": nil, "bbk_here": {EndpointKind}, "bbk_both": {"library_service", EndpointKind}, "bbk_library": {"library_service"}} {
		keys[name] = admin.APIKey{ID: name, AccountID: f.home.id, PublicKey: f.user.key, Services: services}
	}
	for name := range keys {
		want := http.StatusOK
		if name == "bbk_library" {
			want = http.StatusUnauthorized
		}
		for _, path := range []string{"/v1/models", "/export/v1/state"} {
			assert.Equal(t, want, f.do(t, asKey(name), http.MethodGet, path, nil, false).status, "%s at %s", name, path)
		}
	}
}
