package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/stretchr/testify/require"
)

// TestServedOverNATS calls the model routes under /api/v1 through the NATS
// API bridge, as an agent on another host would.
func TestServedOverNATS(t *testing.T) {
	connect := testNATS(t)

	f := newFixture(t, func(o *Options) { o.Server.NATSAPI = true })
	f.gw.ServerOptions.MessengerAccountID = f.home.id
	mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
	require.NoError(t, err)
	f.gw.MessengerClient = mc
	require.NoError(t, f.gw.StartNATSAPI())
	require.NoError(t, mc.Client.Conn.Flush())
	require.Equal(t, ServiceName, f.gw.NATSAPI.Name())

	client := natsapi.NewClient(connect())
	body, _ := json.Marshal(map[string]any{"model": "embed", "input": []string{"a"}})
	req, err := natsapi.NewRequest(context.Background(), "POST", ServiceName, "/api/v1/embeddings", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+f.user.token)
	resp, err := client.Do(req)
	require.NoError(t, err)
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
	var ans EmbeddingResponse
	require.NoError(t, json.Unmarshal(raw, &ans))
	require.Len(t, ans.Data, 1)
	require.Equal(t, f.user.identity, f.usage.last(t).UserID)
}

// TestCloseClosesTheMessengerConnection: the gateway's messenger
// connection ends with the gateway, so a restart of the services opens a
// new one and leaves none behind.
func TestCloseClosesTheMessengerConnection(t *testing.T) {
	connect := testNATS(t)
	for range 2 {
		f := newFixture(t, func(o *Options) { o.Server.NATSAPI = true })
		f.gw.ServerOptions.MessengerAccountID = f.home.id
		nc := connect()
		mc, err := messenger.NewClientFromConn(nc, "unit_testing", ServiceName)
		require.NoError(t, err)
		f.gw.MessengerClient = mc
		require.NoError(t, f.gw.StartNATSAPI())
		f.gw.Close()
		require.True(t, nc.IsClosed(), "the messenger connection is closed with the gateway")
		f.gw.Close() // idempotent
	}
}
