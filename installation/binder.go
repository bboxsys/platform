package installation

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
)

const (
	// maxBoundTokens bounds the tokens a Binder keeps.
	maxBoundTokens = 4096
	// bindTimeout bounds one exchange.
	bindTimeout = 5 * time.Second
)

// Binder exchanges a bearer for one that is good at a single service
// (POST /api/v1/service-tokens), for a process without the admin server: its
// own identities' before it calls another service, and that of whoever it
// asks another service for. It is a client.TokenBinder.
//
// A token is asked for with the bearer it replaces and with no right of this
// process: a process gets nothing it was not handed. It is kept in memory,
// under the SHA-256 of that bearer, and used for half of its life; while the
// admin server does not answer, until shortly before its end.
type Binder struct {
	o   ClientOptions
	now func() time.Time

	mu     sync.Mutex
	kept   map[boundKey]boundToken
	asking map[boundKey]*sync.Mutex
	// away is until when nothing is asked, after a question that was not
	// answered; why is its error.
	away time.Time
	why  error
}

type boundKey struct {
	bearer            [sha256.Size]byte
	account, audience string
}

type boundToken struct {
	token string
	// fresh is until when it is used without asking, last until when it is
	// used at all.
	fresh, last time.Time
}

// NewBinder is a Binder over the admin server at adminURL. c carries the
// trusted authorities, as ClientOptions.Client does.
func NewBinder(adminURL string, c *http.Client) *Binder {
	return &Binder{o: ClientOptions{BaseURL: adminURL, Client: c}, now: time.Now,
		kept: map[boundKey]boundToken{}, asking: map[boundKey]*sync.Mutex{}}
}

// boundMargin is how long before its end a token is used no more.
const boundMargin = 30 * time.Second

// awayPause is how long nothing is asked after a question that was not
// answered: those that waited for it do not each wait again.
const awayPause = time.Second

// BindToken implements client.TokenBinder. Its errors wrap ErrUnavailable,
// but for a bearer the admin server refuses, and carry no token.
func (b *Binder) BindToken(ctx context.Context, accountID, bearer, audience string) (string, error) {
	if client.IsAPIKey(bearer) {
		return bearer, nil
	}
	claims, err := user.DecodeUserClaims(bearer)
	if err != nil {
		return "", fmt.Errorf("POST %s: the bearer is no token", client.ServiceTokenPath)
	}
	if claims.Audience != "" {
		return bearer, nil
	}
	key := boundKey{sha256.Sum256([]byte(bearer)), accountID, audience}
	b.mu.Lock()
	t, one := b.kept[key], b.asking[key]
	if b.now().Before(t.fresh) {
		b.mu.Unlock()
		return t.token, nil
	}
	if one == nil {
		one = &sync.Mutex{}
		b.asking[key] = one
	}
	b.mu.Unlock()

	// One question at a time for a bearer and a service.
	one.Lock()
	defer one.Unlock()
	b.mu.Lock()
	t = b.kept[key]
	paused, err := b.now().Before(b.away), b.why
	b.mu.Unlock()
	if b.now().Before(t.fresh) {
		return t.token, nil
	}
	var got boundToken
	if !paused {
		got, err = b.ask(ctx, accountID, bearer, audience)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.asking, key)
	if err != nil {
		if !paused && !isRefusal(err) && ctx.Err() == nil {
			b.away, b.why = b.now().Add(awayPause), err
		}
		if b.now().Before(t.last) && !isRefusal(err) {
			return t.token, nil
		}
		delete(b.kept, key)
		return "", err
	}
	b.keep(key, got)
	return got.token, nil
}

// refusedBearer is a 4xx of the exchange: the admin server answered, and
// gives nothing for this bearer.
type refusedBearer struct{ status int }

func (e refusedBearer) Error() string {
	return fmt.Sprintf("POST %s: status %d", client.ServiceTokenPath, e.status)
}

func isRefusal(err error) bool {
	_, ok := err.(refusedBearer)
	return ok
}

func (b *Binder) ask(ctx context.Context, accountID, bearer, audience string) (boundToken, error) {
	answer, err := Send(ctx, b.o, Call{Method: http.MethodPost, Path: client.ServiceTokenPath, Bearer: bearer, Account: accountID,
		Body: client.ServiceTokenRequest{Audience: audience}, Timeout: bindTimeout})
	if err != nil {
		return boundToken{}, err
	}
	if answer.Status != http.StatusOK {
		return boundToken{}, refusedBearer{answer.Status}
	}
	var out client.ServiceToken
	if err := answer.Decode(&out); err != nil {
		return boundToken{}, err
	}
	// Never sent on unless it is what was asked for: a token good at that
	// service alone.
	claims, err := user.ValidateBoundToken(out.Token, accountID)
	if err != nil || claims.Audience != audience {
		return boundToken{}, fmt.Errorf("POST %s: %w: the answer is no token for the service", client.ServiceTokenPath, ErrUnavailable)
	}
	// By this host's clock and the token's own length, so that a clock that
	// disagrees with the admin server's neither keeps it too long nor asks
	// at every request.
	now, life := b.now(), time.Duration(claims.Expires-claims.IssuedAt)*time.Second
	return boundToken{token: out.Token, fresh: now.Add(life / 2), last: now.Add(life - min(boundMargin, life/2))}, nil
}

// keep adds a token, and drops those that are over; with maxBoundTokens in
// use it drops the one that ends first. Called with mu held.
func (b *Binder) keep(key boundKey, t boundToken) {
	if len(b.kept) >= maxBoundTokens {
		now := b.now()
		var first boundKey
		var at time.Time
		for k, old := range b.kept {
			if !now.Before(old.last) {
				delete(b.kept, k)
			} else if at.IsZero() || old.last.Before(at) {
				first, at = k, old.last
			}
		}
		if len(b.kept) >= maxBoundTokens {
			delete(b.kept, first)
		}
	}
	b.kept[key] = t
}
