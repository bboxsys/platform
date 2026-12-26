package ai

import (
	"context"
	"strings"
)

// The headers with which a provider in gateway mode names the caller a
// model call is made for, when its host turned that on
// (instance.ModelGateway.Attribution): the caller's account, the caller,
// and the session. The model gateway records them on the call's usage
// record (RunRecord.OnBehalfAccount, OnBehalfUser, SessionID) and uses
// them for nothing else: they are the key holder's own claim, never an
// identity the gateway checks or grants.
const (
	HeaderGatewayAccount = "X-Gateway-Account"
	HeaderGatewayUser    = "X-Gateway-User"
	HeaderGatewaySession = "X-Gateway-Session"
)

// MaxGatewayCallerValue bounds each value of GatewayCallerHeaders, in
// bytes. The gateway takes a longer value for absent and never cuts one:
// a cut id would name someone else.
const MaxGatewayCallerValue = 128

type runSessionKey struct{}

// WithRunSession returns a context that carries the id of the session a
// run belongs to. Service sets it on every run's context.
func WithRunSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, runSessionKey{}, sessionID)
}

// RunSessionFromContext returns the session id placed by WithRunSession.
func RunSessionFromContext(ctx context.Context) string {
	id, _ := ctx.Value(runSessionKey{}).(string)
	return id
}

// GatewayCallerHeaders are the headers that name the caller of a run to
// the model gateway, from the run's context (WithCaller, WithRunSession):
// only those with a value, and only values a header can carry (printable
// ASCII, at most MaxGatewayCallerValue bytes); a value that is not is left
// out, never altered. The bearer is never among them.
func GatewayCallerHeaders(ctx context.Context) map[string]string {
	out := map[string]string{}
	set := func(name, v string) {
		v = strings.TrimSpace(v)
		if v == "" || len(v) > MaxGatewayCallerValue {
			return
		}
		for i := 0; i < len(v); i++ {
			if v[i] < ' ' || v[i] > '~' {
				return
			}
		}
		out[name] = v
	}
	if c, ok := CallerFromContext(ctx); ok {
		set(HeaderGatewayAccount, c.AccountID)
		set(HeaderGatewayUser, c.UserID)
	}
	set(HeaderGatewaySession, RunSessionFromContext(ctx))
	return out
}
