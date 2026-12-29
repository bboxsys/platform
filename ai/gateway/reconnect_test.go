package gateway

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheGatewaysConnectionReconnectsForever: with ReconnectForever the
// gateway's own NATS connection tries for as long as the gateway is open,
// and Close ends it. Without, it gives up after its ten minutes, as before.
func TestTheGatewaysConnectionReconnectsForever(t *testing.T) {
	for _, forever := range []bool{false, true} {
		f := newFixture(t, func(o *Options) {
			o.ReconnectForever = forever
			o.Server.Messenger, o.Server.MessengerServerURL = true, "nats://127.0.0.1:1"
		})
		nc := f.gw.natsConn()
		require.NotNil(t, nc)
		assert.Equal(t, forever, nc.Opts.MaxReconnect < 0)
		assert.Equal(t, forever, nc.Opts.IgnoreAuthErrorAbort)
		assert.False(t, nc.IsClosed())
		f.gw.Close()
		assert.True(t, nc.IsClosed())
	}
}
