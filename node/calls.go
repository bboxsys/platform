package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

// Calls and events between a hub and one node (docs/NODES.md, section
// 7). Besides its status, a node may publish its events and its answers,
// and the hub may send it calls, each on subjects that name the node:
//
//	node.{name}.event.{kind}    node to hub: an event the node chose to share
//	node.{name}.call.{op}       hub to node: a call the node chose to answer
//	node.{name}.reply.{id}      node to hub: the answer of a call
//
// The node user's JWT allows these and nothing else, so a node never hears
// another node's calls and never answers as another node. What a node
// answers and shares is the product's: the platform carries bytes.

// MaxCallBytes bounds a call's body and an answer's.
const MaxCallBytes = 64 << 10

// opName is what an op or an event kind must match.
var opName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}(\.[a-z][a-z0-9_]{0,31}){0,3}$`)

// ValidOp says whether s is an op or event kind: dotted lower-case words.
func ValidOp(s string) bool { return opName.MatchString(s) }

// CallSubject is node.{name}.call.{op}.
func CallSubject(name, op string) string { return "node." + name + ".call." + op }

// CallWildcard is every call of a node: node.{name}.call.>.
func CallWildcard(name string) string { return "node." + name + ".call.>" }

// ReplySubject is node.{name}.reply.{id}.
func ReplySubject(name, id string) string { return "node." + name + ".reply." + id }

// EventSubject is node.{name}.event.{kind}.
func EventSubject(name, kind string) string { return "node." + name + ".event." + kind }

// EventWildcard is every node's events of a kind: node.*.event.{kind}.
func EventWildcard(kind string) string { return "node.*.event." + kind }

// Answer is a call's answer: an HTTP-like status and a JSON body.
type Answer struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// Handler answers one call of op with body; ctx ends after the call's
// timeout.
type Handler func(ctx context.Context, op string, body []byte) Answer

// ErrNoAnswer is a call that got no answer in time: the node is not
// linked, does not answer that op, or is slow.
var ErrNoAnswer = errors.New("node: no answer")

// Serve answers the calls of node name on nc (a connection in the account
// the node's leaf remote binds) with h until the subscription is
// drained. A call without a reply subject under the node's own, or with
// a body over MaxCallBytes, or of an op ValidOp refuses, is dropped.
func Serve(nc *nats.Conn, name string, timeout time.Duration, h Handler) (*nats.Subscription, error) {
	prefix := "node." + name + ".call."
	replyPrefix := "node." + name + ".reply."
	return nc.Subscribe(CallWildcard(name), func(m *nats.Msg) {
		op := m.Subject[len(prefix):]
		if len(m.Reply) <= len(replyPrefix) || m.Reply[:len(replyPrefix)] != replyPrefix || !ValidOp(op) || len(m.Data) > MaxCallBytes {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			a := h(ctx, op, m.Data)
			b, err := json.Marshal(a)
			if err != nil || len(b) > MaxCallBytes {
				b, _ = json.Marshal(Answer{Status: 500, Body: json.RawMessage(`{"error":"the answer is too large"}`)})
			}
			_ = nc.Publish(m.Reply, b)
		}()
	})
}

// Call sends op with body (JSON) to node name over nc (a connection in
// the hub's nodes account) and waits for its answer until ctx ends.
func Call(ctx context.Context, nc *nats.Conn, name, op string, body any) (Answer, error) {
	if !ValidOp(op) {
		return Answer{}, fmt.Errorf("node: %q is not an op", op)
	}
	var data []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return Answer{}, err
		}
		data = b
	}
	if len(data) > MaxCallBytes {
		return Answer{}, errors.New("node: the call is too large")
	}
	reply := ReplySubject(name, nuid.Next())
	sub, err := nc.SubscribeSync(reply)
	if err != nil {
		return Answer{}, err
	}
	defer sub.Unsubscribe()
	if err := sub.AutoUnsubscribe(1); err != nil {
		return Answer{}, err
	}
	if err := nc.PublishMsg(&nats.Msg{Subject: CallSubject(name, op), Reply: reply, Data: data}); err != nil {
		return Answer{}, err
	}
	m, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return Answer{}, ErrNoAnswer
	}
	var a Answer
	if len(m.Data) > MaxCallBytes || json.Unmarshal(m.Data, &a) != nil {
		return Answer{}, errors.New("node: the answer does not decode")
	}
	return a, nil
}
