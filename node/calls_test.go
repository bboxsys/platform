package node

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// A call reaches the node's handler and its answer the caller; a call
// whose reply is not under the node's own, or whose op is not an op, or
// whose body is too large, is dropped.
func TestServeAndCall(t *testing.T) {
	srv := startNATS(t)
	nodeConn, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	defer nodeConn.Close()
	hubConn, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	defer hubConn.Close()

	var mu sync.Mutex
	var ops []string
	sub, err := Serve(nodeConn, "edge", time.Second, func(_ context.Context, op string, body []byte) Answer {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op)
		return Answer{Status: 200, Body: body}
	})
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, nodeConn.Flush())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a, err := Call(ctx, hubConn, "edge", "items.state", map[string]string{"state": "done"})
	require.NoError(t, err)
	require.Equal(t, 200, a.Status)
	require.JSONEq(t, `{"state":"done"}`, string(a.Body))

	_, err = Call(ctx, hubConn, "edge", "Items", nil)
	require.Error(t, err, "an op in capitals is sent")

	// A reply subject outside the node's own gets no answer.
	inbox, err := hubConn.SubscribeSync("elsewhere.>")
	require.NoError(t, err)
	require.NoError(t, hubConn.PublishMsg(&nats.Msg{Subject: CallSubject("edge", "items.list"), Reply: "elsewhere.x", Data: []byte(`{}`)}))
	big, _ := json.Marshal(map[string]string{"x": strings.Repeat("a", MaxCallBytes)})
	require.NoError(t, hubConn.PublishMsg(&nats.Msg{Subject: CallSubject("edge", "items.list"), Reply: ReplySubject("edge", "big"), Data: big}))
	require.NoError(t, hubConn.Flush())
	_, err = inbox.NextMsg(300 * time.Millisecond)
	require.Error(t, err, "an answer went outside the node's reply subjects")
	mu.Lock()
	require.Equal(t, []string{"items.state"}, ops)
	mu.Unlock()

	short, cancelShort := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelShort()
	_, err = Call(short, hubConn, "other", "items.list", nil)
	require.ErrorIs(t, err, ErrNoAnswer)
}

func TestValidOp(t *testing.T) {
	for op, want := range map[string]bool{"items.list": true, "ask": true, "items": true, "Items": false, "items..list": false,
		"items.>": false, "items.*": false, "": false, "a.b.c.d": true, "a.b.c.d.e": false} {
		require.Equal(t, want, ValidOp(op), op)
	}
}
