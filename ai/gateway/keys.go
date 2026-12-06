package gateway

import (
	"context"
	"strings"

	"github.com/bboxsys/platform/apicontract"
)

// KeyPrefix starts every gateway key, so authenticate can tell one from a
// platform token without a store read.
const KeyPrefix = "bgw_"

// IsGatewayKey reports whether a bearer is a gateway key.
func IsGatewayKey(token string) bool {
	return strings.HasPrefix(token, KeyPrefix)
}

// keyCaller resolves a gateway key to its caller. False for a key that
// is unknown, revoked or expired, or whose identity no longer exists.
// STUB: replaced by the gateway keys work.
func (s *Server) keyCaller(ctx context.Context, token string) (Caller, bool) {
	return Caller{}, false
}

// addKeyRoutes registers the gateway key routes. STUB.
func (s *Server) addKeyRoutes(handle routeHandle) {}

// keyOperations describes the gateway key routes. STUB.
func keyOperations() []apicontract.Operation { return nil }
