package gateway

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestBearerOfAnIdentityNoLongerOnRecord: the gateway's bearer check asks
// the identity store, so a token stays good only while its identity is on
// record and was issued at or after the identity's not-before.
func TestBearerOfAnIdentityNoLongerOnRecord(t *testing.T) {
	f := newFixture(t)
	assert.Equal(t, http.StatusOK, f.do(t, f.user, "GET", "/v1/models", nil, true).status)
	assert.Equal(t, http.StatusOK, f.do(t, f.agent, "GET", "/v1/models", nil, true).status)

	// Not-before after the token's issue time: refused.
	f.ids.users[f.user.key].TokensValidAfter = time.Now().Add(time.Minute).Unix()
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.user, "GET", "/v1/models", nil, true).status)

	// Deleted: refused.
	delete(f.ids.users, f.agent.key)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.agent, "GET", "/v1/models", nil, true).status)
}
