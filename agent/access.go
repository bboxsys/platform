package agent

import (
	"context"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
)

// The agent's access: the roles and NATS permissions its JWT carries
// (docs/AGENT_PAIRING_AND_SECRETS.md, "Permissions of a managed agent"). The
// admin answers, with the product section, the version of the access it would
// issue now. An agent that was away when they changed heard no notice, and
// renews when it reads a version that is not its JWT's.

// accessWait bounds how long a read of the section waits for the renewal it
// asked for: the product then runs with the access the agent has, and the
// renewal is tried again on its own.
const accessWait = 10 * time.Second

// accessAsk asks serve to renew the JWT for the access version want; done is
// closed once that was tried, or when the JWT has it already.
type accessAsk struct {
	want string
	done chan struct{}
}

// access is the version of the access the current JWT carries, "" when it
// cannot be read.
func (s *session) access() string {
	claims, err := jwt.DecodeUserClaims(s.token())
	if err != nil {
		return ""
	}
	return user.AccessVersion(claims)
}

// accessDue reports whether the JWT should be renewed for want, the version
// the admin answered: "" is an admin from before the field, and a version
// that a renewal did not bring is not asked for again, or each reconnect that
// follows a renewal would renew once more.
func (s *session) accessDue(want string) bool {
	if want == "" {
		return false
	}
	have := s.access()
	s.mu.Lock()
	defer s.mu.Unlock()
	if have == want {
		s.accessMissed = ""
		return false
	}
	return have != "" && s.accessMissed != want
}

// accessTried records a renewal made for want, and reports whether the JWT
// it brought is of another version.
func (s *session) accessTried(want string) bool {
	if s.access() == want {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accessMissed = want
	return true
}

// takeAccess has the JWT renewed when want, the access version the admin
// answered over a link, is not its own, and waits until that was tried,
// accessWait at most. asks is read by the serve of that link.
func (a *app) takeAccess(ctx context.Context, s *session, asks chan<- accessAsk, want string) {
	if !s.accessDue(want) {
		return
	}
	ask := accessAsk{want: want, done: make(chan struct{})}
	limit := time.NewTimer(accessWait)
	defer limit.Stop()
	select {
	case asks <- ask:
	case <-limit.C:
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-ask.done:
	case <-limit.C:
	case <-ctx.Done():
	}
}

// answerAsks tells each ask that its renewal was tried, and answers none
// left.
func answerAsks(asked []accessAsk) []accessAsk {
	for _, ask := range asked {
		close(ask.done)
	}
	return nil
}

// followAccess is takeAccess for an agent without a product, which reads no
// section: once now, and at each value of again (a reconnect).
func (a *app) followAccess(ctx context.Context, s *session, l *link, asks chan<- accessAsk, again <-chan struct{}) {
	retry := newRetry(a.runRetry)
	defer retry.clear()
	for {
		retry.clear()
		if _, want, err := l.readSection(ctx); err == nil {
			a.takeAccess(ctx, s, asks, want)
		} else {
			retry.set()
		}
		select {
		case <-ctx.Done():
			return
		case <-again:
		case <-retry.c:
		}
	}
}
