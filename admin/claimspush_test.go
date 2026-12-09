package admin

import (
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClaimsPushWithoutCollectors (0124): a process without collectors
// has the admin push queued account claims on its own system connection:
// what was queued before it opens, a revocation at once while it is up,
// and after a refused open, at the next try.
func TestClaimsPushWithoutCollectors(t *testing.T) {
	oldPoll, oldEvery := claimsRetryPoll, claimsRetryEvery
	claimsRetryPoll, claimsRetryEvery = 10*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { claimsRetryPoll, claimsRetryEvery = oldPoll, oldEvery })

	f := newVaultFixture(t)
	require.Nil(t, f.as.collectors, "no collectors run")
	srv := startTestNATS(t)
	sink := &claimsSink{jwts: map[string]string{}}
	responder := natsConnect(t, srv)
	_, err := responder.Subscribe("$SYS.REQ.ACCOUNT.*.CLAIMS.UPDATE", func(m *nats.Msg) {
		id := strings.Split(m.Subject, ".")[3]
		sink.mu.Lock()
		sink.jwts[id] = string(m.Data)
		sink.mu.Unlock()
		_ = m.Respond([]byte(`{"data":{"code":200}}`))
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	revokes := func(publicKey string) bool {
		claims, err := jwt.DecodeAccountClaims(sink.get(f.tenant))
		if err != nil {
			return false
		}
		_, ok := claims.Revocations[publicKey]
		return ok
	}
	queued := func() []string {
		f.as.claimUpdatesMu.Lock()
		defer f.as.claimUpdatesMu.Unlock()
		return append([]string(nil), f.as.claimUpdates...)
	}

	// Before any connection: the revocation is queued.
	r := f.as_(f.member, f.tenant, "POST", "/api/v1/users/me/revoke-sessions", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, []string{f.tenant}, queued())

	// The first open is refused, the next one connects and pushes.
	var opens, closes atomic.Int32
	open := func() (*nats.Conn, func(), error) {
		if opens.Add(1) == 1 {
			return nil, nil, errors.New("refused")
		}
		nc, err := nats.Connect(srv.ClientURL())
		if err != nil {
			return nil, nil, err
		}
		return nc, func() { closes.Add(1); nc.Close() }, nil
	}
	require.NoError(t, f.as.startClaimsPush(open))
	assert.Error(t, f.as.startClaimsPush(open), "one push per admin")
	assert.Equal(t, int32(1), opens.Load())
	assert.Equal(t, []string{f.tenant}, queued(), "nothing pushed over no connection")
	require.Eventually(t, func() bool { return len(queued()) == 0 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(2), opens.Load(), "tried again after claimsRetryEvery")
	assert.True(t, revokes(f.member.user.PublicKey), "the controller was told")

	// While it is up, a revocation is pushed at once.
	r = f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/users/me/revoke-sessions", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Empty(t, queued())
	assert.True(t, revokes(f.tenantAdmin.user.PublicKey))

	// Close stops it and closes the connection, once.
	f.as.stopClaimsPush()
	f.as.stopClaimsPush()
	assert.Equal(t, int32(1), closes.Load())
	assert.Nil(t, f.as.claimsConn())
}

// TestStartClaimsPushNeedsAController: without a controller URL nothing
// starts.
func TestStartClaimsPushNeedsAController(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	assert.Error(t, as.StartClaimsPush(CollectorOptions{}))
	assert.Nil(t, as.claimsPush.Load())
}
