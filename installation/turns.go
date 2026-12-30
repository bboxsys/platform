package installation

import (
	"container/list"
	"net"
	"net/http"
	"sync"

	"github.com/bboxsys/platform/clientip"
)

// turns lets a few questions out at once and has the others wait. Each
// address that waits has the next turn in rotation, whatever another has
// waiting: many questions of one address wait behind each other and not in
// front of somebody else's. A turn is never kept back while anybody wants
// it, and nobody is refused one.
type turns struct {
	mu   sync.Mutex
	free int
	// waiting has the addresses with a question that waits, and order the same
	// ones, whose turn is next first. A turn is free only while both are empty.
	waiting map[string]*waitingAddress
	order   list.List // of *waitingAddress
}

type waitingAddress struct {
	address   string
	questions list.List // of chan struct{}, closed when it is its turn
}

func newTurns(most int) *turns {
	return &turns{free: most, waiting: map[string]*waitingAddress{}}
}

// take waits for a turn, which give ends.
func (t *turns) take(address string) {
	t.mu.Lock()
	if t.free > 0 {
		t.free--
		t.mu.Unlock()
		return
	}
	a := t.waiting[address]
	if a == nil {
		a = &waitingAddress{address: address}
		t.waiting[address] = a
		t.order.PushBack(a)
	}
	turn := make(chan struct{})
	a.questions.PushBack(turn)
	t.mu.Unlock()
	<-turn
}

// give ends a turn: it is the next address's, or free.
func (t *turns) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := t.order.Front()
	if next == nil {
		t.free++
		return
	}
	a := next.Value.(*waitingAddress)
	close(a.questions.Remove(a.questions.Front()).(chan struct{}))
	if a.questions.Len() > 0 {
		t.order.MoveToBack(next)
		return
	}
	t.order.Remove(next)
	delete(t.waiting, a.address)
}

// addressOf is the client address the questions of a request count under: the
// connection's peer, or behind a trusted proxy the one it names
// (clientip.FromRequest). An IPv6 host has a /64 to itself, which is one
// address here. "" for a request without one, as those over NATS are.
func addressOf(r *http.Request) string {
	ip := clientip.FromRequest(r)
	if ip != nil && ip.To4() == nil {
		ip = ip.Mask(net.CIDRMask(64, 128))
	}
	if ip == nil {
		return ""
	}
	return ip.String()
}
