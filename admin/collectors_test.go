package admin

import (
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nobodyThere is a NATS address where nothing listens.
func nobodyThere(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return "nats://" + l.Addr().String()
}

// TestCollectorsReconnectForever: with ReconnectForever each connection of
// the collectors and of the claims push tries for as long as it is open, a
// refused authorization included, and the close of what opened it ends it.
// Without, a connection gives up after its ten minutes, as before.
func TestCollectorsReconnectForever(t *testing.T) {
	for _, forever := range []bool{false, true} {
		as := newTestAdminServer(t, t.TempDir()+"/admin.db")
		require.NoError(t, as.InitLogStore(t.TempDir()+"/logs.db", 10))
		sys, err := as.GetSysAccountID()
		require.NoError(t, err)
		tenant := makeAccount(t, as, "tenant")
		o := CollectorOptions{Application: "unit_testing", ControllerURL: nobodyThere(t), ReconnectForever: forever}

		check := func(nc *nats.Conn) {
			t.Helper()
			require.NotNil(t, nc)
			assert.Equal(t, forever, nc.Opts.MaxReconnect < 0)
			assert.Equal(t, forever, nc.Opts.IgnoreAuthErrorAbort)
			assert.False(t, nc.IsClosed())
		}
		require.NoError(t, as.StartClaimsPush(o))
		pushed := as.claimsPush.Load().nc
		check(pushed)
		col, err := as.StartCollectors(o)
		require.NoError(t, err)
		conns := []*nats.Conn{}
		for _, account := range []string{sys, as.AdminAccountID(), tenant} {
			check(col.Conn(account))
			conns = append(conns, col.Conn(account))
		}
		later := makeAccount(t, as, "later")
		col.AddAccount(later, "later")
		check(col.Conn(later))
		gone := col.Conn(later)
		col.RemoveAccount(later)
		assert.True(t, gone.IsClosed(), "the account is gone")

		as.Close()
		for _, nc := range append(conns, pushed) {
			assert.Eventually(t, nc.IsClosed, 5*time.Second, 10*time.Millisecond)
		}
	}
}
