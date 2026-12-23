package client

import (
	"container/list"
	"sync"
	"time"
)

// The sign-in limit per client address: a bucket of signInBurst attempts,
// refilled at signInBurst a minute. An address idle for signInIdle is
// dropped, and at most signInMaxAddresses are kept, the least recently seen
// dropped first.
const (
	signInBurst        = 10
	signInRefill       = time.Minute / signInBurst
	signInIdle         = 15 * time.Minute
	signInMaxAddresses = 10000
)

type signInBucket struct {
	address string
	tokens  float64
	last    time.Time
}

// signInLimiter is the in-memory token bucket of the password routes,
// keyed by client address. It is taken before any password check, so a
// guessing loop costs the server no bcrypt; the ID middleware has looked
// the user up by e-mail by then.
type signInLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	byAddr  map[string]*list.Element
	recency *list.List // front: most recently seen
}

func newSignInLimiter(now func() time.Time) *signInLimiter {
	return &signInLimiter{now: now, byAddr: map[string]*list.Element{}, recency: list.New()}
}

// take spends one attempt of the address. When the bucket is empty it
// returns false and how long until the next attempt is allowed.
func (l *signInLimiter) take(address string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.prune(now)
	var b *signInBucket
	if e, ok := l.byAddr[address]; ok {
		b = e.Value.(*signInBucket)
		elapsed := now.Sub(b.last)
		if elapsed > 0 {
			b.tokens += float64(elapsed) / float64(signInRefill)
			if b.tokens > signInBurst {
				b.tokens = signInBurst
			}
		}
		b.last = now
		l.recency.MoveToFront(e)
	} else {
		for l.recency.Len() >= signInMaxAddresses {
			l.drop(l.recency.Back())
		}
		b = &signInBucket{address: address, tokens: signInBurst, last: now}
		l.byAddr[address] = l.recency.PushFront(b)
	}
	if b.tokens < 1 {
		return false, time.Duration((1 - b.tokens) * float64(signInRefill))
	}
	b.tokens--
	return true, 0
}

// prune drops the addresses idle for signInIdle, oldest first.
func (l *signInLimiter) prune(now time.Time) {
	for e := l.recency.Back(); e != nil; e = l.recency.Back() {
		if now.Sub(e.Value.(*signInBucket).last) < signInIdle {
			return
		}
		l.drop(e)
	}
}

func (l *signInLimiter) drop(e *list.Element) {
	delete(l.byAddr, e.Value.(*signInBucket).address)
	l.recency.Remove(e)
}

// size is the number of addresses held, for tests.
func (l *signInLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recency.Len()
}
