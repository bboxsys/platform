package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMessengerReconnectForever: the option reaches the server's messenger
// connection and each account connection, and a server that is not made
// leaves no connection behind.
func TestMessengerReconnectForever(t *testing.T) {
	for _, forever := range []bool{false, true} {
		o := &ServerOptions{Application: "unit_testing", Component: "forever", Messenger: true,
			MessengerServerURL: "nats://127.0.0.1:1", MessengerReconnectForever: forever,
			CertificateFile: "missing.pem", PrivateKeyFile: "missing.key"}
		s, err := NewServer(o)
		require.Error(t, err)
		nc := s.MessengerClient.Client.Conn
		assert.Equal(t, forever, nc.Opts.MaxReconnect < 0)
		assert.True(t, nc.IsClosed())

		account, end, err := s.defaultAccountConnector()("ACCOUNT", "", "")
		require.NoError(t, err)
		assert.Equal(t, forever, account.Opts.MaxReconnect < 0)
		assert.False(t, account.IsClosed())
		end()
		assert.True(t, account.IsClosed())
	}
}
