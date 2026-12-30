package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/bboxsys/platform/user"
)

// Tokens for one service (docs/INSTALLATION.md, "Bearers for one service"):
// the agent exchanges its JWT at the admin server for a token that is good
// at one service alone, and sends that service nothing else. The hub says
// which service wants one, by the name the token carries: its audience.

const (
	// serviceTokenPath is where the JWT is exchanged
	// (client.ServiceTokenPath; the agent links nothing of the admin's).
	serviceTokenPath = "/api/v1/service-tokens"
	// serviceTokenTimeout bounds one exchange.
	serviceTokenTimeout = 5 * time.Second
	// serviceTokenMargin is how long before its end a token is used no more.
	serviceTokenMargin = 30 * time.Second
	// serviceTokenPause is how long nothing is asked for a service after an
	// exchange that failed: the requests that waited for it do not each wait
	// again.
	serviceTokenPause = time.Second
)

// ServiceTokenSubject is the NATS subject of the exchange. An agent whose
// publish list is restricted needs it there when it is told audiences.
const ServiceTokenSubject = "api." + adminService + ".POST.service-tokens"

// serviceTokens are the tokens of one Env by audience, kept in memory. Each
// is used for half of its life, and while the admin server does not answer
// until shortly before its end.
type serviceTokens struct {
	// do is a call to the admin server with the agent's JWT (link.Do).
	do func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error)
	// jwt is the agent's current one: a token is asked for anew once it was
	// renewed, since the one before may have been revoked.
	jwt     func() string
	account string
	now     func() time.Time

	mu   sync.Mutex
	kept map[string]*serviceToken
}

type serviceToken struct {
	// mu is held while the token is asked for: one question at a time for a
	// service.
	mu    sync.Mutex
	token string
	// of is the JWT it was exchanged for.
	of string
	// at is when it came, fresh until when it is used without asking, last
	// until when it is used at all.
	at, fresh, last time.Time
	// failed is when a question had no token for an answer, after which
	// nothing is asked for serviceTokenPause; why is its error.
	failed time.Time
	why    error
}

// newServiceTokens reads the wall clock: the monotonic one may stand still
// while a host sleeps, and a token does not.
func newServiceTokens(l *link) *serviceTokens {
	return &serviceTokens{do: l.Do, jwt: l.token, account: l.account, now: func() time.Time { return time.Now().Round(0) }, kept: map[string]*serviceToken{}}
}

// within reports whether now is from at on and before until. A clock that was
// set back to before at does not say how long ago that was.
func within(now, at, until time.Time) bool {
	return !now.Before(at) && now.Before(until)
}

// errRefusedExchange is a 4xx of the exchange: the admin server answered, and
// gives no token.
type errRefusedExchange struct{ status int }

func (e errRefusedExchange) Error() string {
	return fmt.Sprintf("POST %s answered %d", serviceTokenPath, e.status)
}

// token answers the token for a service. An error says that there is none,
// and quotes nothing; the caller sends nothing then.
func (s *serviceTokens) token(ctx context.Context, audience string) (string, error) {
	s.mu.Lock()
	t := s.kept[audience]
	if t == nil {
		t = &serviceToken{}
		s.kept[audience] = t
	}
	s.mu.Unlock()

	t.mu.Lock()
	defer t.mu.Unlock()
	jwt := s.jwt()
	if t.of == jwt && within(s.now(), t.at, t.fresh) {
		return t.token, nil
	}
	err := t.why
	if !within(s.now(), t.failed, t.failed.Add(serviceTokenPause)) {
		if err = s.ask(ctx, t, audience); err == nil {
			t.of = jwt
			return t.token, nil
		}
		if ctx.Err() == nil {
			t.failed, t.why = s.now(), err
		}
	}
	var refused errRefusedExchange
	if errors.As(err, &refused) {
		t.token, t.fresh, t.last = "", time.Time{}, time.Time{}
	}
	if within(s.now(), t.at, t.last) {
		return t.token, nil
	}
	return "", err
}

// ask exchanges the JWT and keeps the answer in t.
func (s *serviceTokens) ask(ctx context.Context, t *serviceToken, audience string) error {
	ctx, cancel := context.WithTimeout(ctx, serviceTokenTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]string{"audience": audience})
	if err != nil {
		return errors.New("POST " + serviceTokenPath + ": the audience does not encode")
	}
	resp, err := s.do(ctx, http.MethodPost, serviceTokenPath, bytes.NewReader(body))
	if err != nil {
		return errors.New("POST " + serviceTokenPath + ": the admin server does not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return errRefusedExchange{resp.StatusCode}
		}
		return fmt.Errorf("POST %s answered %d", serviceTokenPath, resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return errors.New("POST " + serviceTokenPath + ": the answer does not decode")
	}
	// Never sent on unless it is what was asked for: a token of this account
	// that is good at that service alone. Whether it is over, the service
	// says: this host's clock may be ahead by more than the token lasts.
	claims, err := user.DecodeUserClaims(out.Token)
	if err != nil || claims.Issuer != s.account || audience == "" || claims.Audience != audience || claims.Expires <= claims.IssuedAt {
		return errors.New("POST " + serviceTokenPath + ": the answer is no token for the service")
	}
	// By this host's clock and the token's own length: a clock that
	// disagrees with the admin server's neither keeps it too long nor asks
	// at every request.
	now, life := s.now(), time.Duration(claims.Expires-claims.IssuedAt)*time.Second
	t.token, t.at, t.fresh, t.last = out.Token, now, now.Add(life/2), now.Add(life-min(serviceTokenMargin, life/2))
	return nil
}
