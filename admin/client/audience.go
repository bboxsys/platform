package client

import (
	"context"
	"net/http"
	"slices"
)

// A bearer for one service (docs/INSTALLATION.md, "Bearers for one
// service"). A sign-in's token is good at every service that trusts its
// account. Where the services of a product are processes apart, a client
// asks the admin server for a token that names one service, its audience,
// and sends that service nothing else: what it was sent is refused by the
// admin server and by every other service.

// ServiceTokenPath is where a bearer is exchanged for one of one service.
const ServiceTokenPath = "/api/v1/service-tokens"

// ServiceTokenRequest is the body of POST ServiceTokenPath.
type ServiceTokenRequest struct {
	Audience string `json:"audience"`
}

// ServiceToken is its answer: a token of the caller that is good at the
// service named alone.
type ServiceToken struct {
	Token    string `json:"token"`
	Audience string `json:"audience"`
	// ExpiresIn is how many seconds it lasts, never longer than the bearer
	// it was exchanged for.
	ExpiresIn int64 `json:"expires_in"`
}

// BoundRequiredBody is the body of the 403 a user's token that is good
// everywhere is answered where only one made for the service is taken
// (AuthConfig.RequireBound). A console that is older than its installation
// shows the message; it is no 401, on which a console ends its session.
const BoundRequiredBody = `{"result":"error", "message": "a token made for this service is required: reload the page"}`

// TokenBinder exchanges a bearer for one that is good at one service.
// *admin.AdminServer is one, and *installation.Binder in a process without
// the admin server. A bearer that is an API key, or was made for one service
// already, is answered as it is: neither is exchanged. An error is no
// answer, and nothing is sent then.
type TokenBinder interface {
	BindToken(ctx context.Context, accountID, bearer, audience string) (string, error)
}

// audienceContextKey holds the audiences a route takes besides its
// service's own.
type audienceContextKey struct{}

// AlsoFor lets a route take the tokens made for the services audiences
// names, besides those its service takes. h is the route with its wrapper
// (Bearer, BearerSession). It is for the few routes a service asks on behalf
// of the person whose request it has, and that reach what is that person's own
// and nothing else: whoever has the service has those tokens, and can ask the
// route too.
func AlsoFor(audiences func() []string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r.WithContext(context.WithValue(r.Context(), audienceContextKey{}, audiences())))
	}
}

// takesAudience reports whether a token with the audience is taken for the
// request of ctx.
func (auth *Auth) takesAudience(ctx context.Context, audience string) bool {
	if audience == "" || audience == auth.audience {
		return true
	}
	also, _ := ctx.Value(audienceContextKey{}).([]string)
	return slices.Contains(also, audience)
}

// refuseUnbound says that a user came with a token that is good everywhere,
// and answers 403 and reports true where none is taken.
func (auth *Auth) refuseUnbound(w http.ResponseWriter, r *http.Request, subject string) bool {
	if auth.unbound != nil {
		auth.unbound()
	}
	if !auth.requireBound {
		return false
	}
	auth.l.RefusedE(r).Str("subject", subject).Msg("authorization failed: a token made for this service is required")
	http.Error(w, BoundRequiredBody, http.StatusForbidden)
	return true
}
