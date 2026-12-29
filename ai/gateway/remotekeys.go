package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/logger"
)

// RemoteOptions are where the other service is and who asks it.
type RemoteOptions = installation.ClientOptions

// How long a RemoteKeys uses what it was told.
const (
	// remoteKeyFresh is how long a key is used without asking again.
	remoteKeyFresh = time.Minute
	// remoteKeyStale is how old a key may get while the admin server does
	// not answer.
	remoteKeyStale = 15 * time.Minute
	// remoteKeyBeforeExpiry is how long before its expiry a minted key is
	// used no more.
	remoteKeyBeforeExpiry = time.Minute
	// remoteKeyTimeout bounds one request for a key: a model call waits for
	// it.
	remoteKeyTimeout = 5 * time.Second
	// remoteKeyPause is how long after a request without an answer no other
	// is sent for the same key.
	remoteKeyPause = 5 * time.Second
	// remoteKeyMaxAnswer bounds an answer: a key of 64 KiB as JSON.
	remoteKeyMaxAnswer = 1 << 20
)

const remoteKeyPath = "/api/v1/ai/upstream-keys/{name}"

// RemoteKeysOptions configure NewRemoteKeys.
type RemoteKeysOptions struct {
	RemoteOptions
	Now func() time.Time
	// Log is told when the admin server stops answering and when it answers
	// again, by name of no key; nil is silent.
	Log *logger.Logger
}

// RemoteKeys is the KeyVault of a gateway in a process without the admin
// server: it asks for each key as an identity with gateway.keys, and keeps
// it in memory alone.
//
// A key is used for a minute before it is asked for again, and never in the
// last minute before its expiry. While the admin server does not answer, a
// key in hand is used until it is 15 minutes old; after that, and for a key
// it never had, Key answers ErrKeysUnavailable. An answer that there is no
// key, or that the credential is of another kind, takes the key out of the
// memory at once, and so does the age at which it may be used no more,
// whether or not anybody asks for it again.
type RemoteKeys struct {
	o RemoteKeysOptions

	mu      sync.Mutex
	entries map[string]*remoteKey
	// away is when the admin server was first seen not to answer, zero
	// while it does.
	away time.Time
}

// remoteKey is what is known of one credential.
type remoteKey struct {
	key string // "" when none is in hand
	// asked is when the request that gave the key was sent, expires the
	// key's own end, zero without one.
	asked, expires time.Time
	// failed is when the last request ended without an answer, zero after
	// one that got one.
	failed time.Time
	// fetch is the request in flight, nil without one.
	fetch *keyFetch
	// forget takes the key out of the memory at the end of its use.
	forget *time.Timer
}

// keyFetch is one request for a key, and what it gave to those who wait.
type keyFetch struct {
	done chan struct{}
	key  string
	err  error
	// stale is set when an Import overtook the request: what it brings is
	// given to those who wait for it and not kept.
	stale bool
}

var _ KeyVault = (*RemoteKeys)(nil)

// NewRemoteKeys is a KeyVault over /api/v1/ai/upstream-keys, as an identity
// with gateway.keys.
func NewRemoteKeys(o RemoteKeysOptions) *RemoteKeys {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &RemoteKeys{o: o, entries: map[string]*remoteKey{}}
}

// usable reports whether the key in hand may be used at now, when it may
// be as old as maxAge.
func (e *remoteKey) usable(now time.Time, maxAge time.Duration) bool {
	return e.key != "" && now.Sub(e.asked) < maxAge &&
		(e.expires.IsZero() || now.Before(e.expires.Add(-remoteKeyBeforeExpiry)))
}

// Key returns the API key stored under name (KeyVault). An error that wraps
// ErrKeysUnavailable says nothing of the key.
func (k *RemoteKeys) Key(ctx context.Context, name string) (string, error) {
	k.mu.Lock()
	e := k.entries[name]
	if e == nil {
		e = &remoteKey{}
		k.entries[name] = e
	}
	now := k.o.Now()
	if e.usable(now, remoteKeyFresh) {
		defer k.mu.Unlock()
		return e.key, nil
	}
	f := e.fetch
	if f == nil {
		if !e.failed.IsZero() && now.Sub(e.failed) < remoteKeyPause {
			defer k.mu.Unlock()
			return e.inHand(name, now)
		}
		f = &keyFetch{done: make(chan struct{})}
		e.fetch = f
		// One request serves all who wait, so it does not end with the
		// first of them.
		go k.fetch(context.WithoutCancel(ctx), name, e, f)
	}
	k.mu.Unlock()
	select {
	case <-f.done:
		return f.key, f.err
	case <-ctx.Done():
		return "", fmt.Errorf("credential %q: %w: %w", name, ErrKeysUnavailable, ctx.Err())
	}
}

// inHand is the answer without the admin server's. The caller holds k.mu.
func (e *remoteKey) inHand(name string, now time.Time) (string, error) {
	if e.usable(now, remoteKeyStale) {
		return e.key, nil
	}
	e.key = ""
	return "", fmt.Errorf("credential %q: %w", name, ErrKeysUnavailable)
}

// fetch asks for one key and gives the answer to those who wait on f.
func (k *RemoteKeys) fetch(ctx context.Context, name string, e *remoteKey, f *keyFetch) {
	defer close(f.done)
	asked := k.o.Now()
	key, expires, err := k.ask(ctx, name)
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.o.Now()
	if e.fetch == f {
		e.fetch = nil
	}
	if errors.Is(err, ErrKeysUnavailable) {
		k.silentLocked(now, err)
		if f.stale {
			f.err = err
			return
		}
		e.failed = now
		f.key, f.err = e.inHand(name, now)
		return
	}
	k.answeredLocked(now)
	f.key, f.err = key, err
	if f.stale {
		return
	}
	e.failed = time.Time{}
	e.key, e.asked, e.expires = key, asked, expires
	if err != nil || !e.usable(now, remoteKeyFresh) {
		// No key, or one in its last minute: it serves this call and is not
		// kept.
		e.key = ""
	}
	k.forgetLocked(e)
}

// forgetLocked has the key in hand leave the memory when it may be used no
// more: a credential nobody asks for again has no other end.
func (k *RemoteKeys) forgetLocked(e *remoteKey) {
	if e.forget != nil {
		e.forget.Stop()
		e.forget = nil
	}
	if e.key == "" {
		return
	}
	now := k.o.Now()
	left := remoteKeyStale - now.Sub(e.asked)
	if !e.expires.IsZero() {
		left = min(left, e.expires.Add(-remoteKeyBeforeExpiry).Sub(now))
	}
	asked := e.asked
	e.forget = time.AfterFunc(left, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if e.asked.Equal(asked) { // not a newer one
			e.key = ""
		}
	})
}

// ask sends the request. Its errors wrap ErrNoKey, ErrKeyType or
// ErrKeysUnavailable and hold the credential's name alone.
func (k *RemoteKeys) ask(ctx context.Context, name string) (string, time.Time, error) {
	a, err := installation.Send(ctx, k.o.RemoteOptions, installation.Call{
		Method: http.MethodGet, Path: remoteKeyPath, Vars: map[string]string{"name": name},
		Timeout: remoteKeyTimeout, MaxAnswer: remoteKeyMaxAnswer,
	})
	if err != nil {
		return "", time.Time{}, keysUnavailable(name, err)
	}
	switch a.Status {
	case http.StatusOK:
		var got admin.UpstreamKey
		if err := a.Decode(&got); err != nil || got.Name != name {
			return "", time.Time{}, keysUnavailable(name, installation.ErrUnavailable)
		}
		if got.Key == "" {
			return "", time.Time{}, fmt.Errorf("credential %q: %w", name, ErrNoKey)
		}
		return got.Key, got.ExpiresAt, nil
	case http.StatusNotFound:
		// The route's own 404 and no other: a server without the route says
		// nothing of the key.
		if says(a, "no key") {
			return "", time.Time{}, fmt.Errorf("credential %q: %w", name, ErrNoKey)
		}
	case http.StatusConflict:
		return "", time.Time{}, fmt.Errorf("credential %q: %w", name, ErrKeyType)
	}
	return "", time.Time{}, keysUnavailable(name, fmt.Errorf("%w: status %d", installation.ErrUnavailable, a.Status))
}

// says reports whether an answer is the error the route writes.
func says(a installation.Answer, msg string) bool {
	var e struct {
		Error string `json:"error"`
	}
	return a.Decode(&e) == nil && e.Error == msg
}

func keysUnavailable(name string, err error) error {
	return fmt.Errorf("credential %q: %w: %w", name, ErrKeysUnavailable, err)
}

// Import stores value under name (KeyVault). What was in hand under the
// name goes, so that the next call asks for the new key.
func (k *RemoteKeys) Import(ctx context.Context, name, value string) error {
	if value == "" {
		return fmt.Errorf("credential %q: %w", name, ErrNoKey)
	}
	a, err := installation.Send(ctx, k.o.RemoteOptions, installation.Call{
		Method: http.MethodPut, Path: remoteKeyPath, Vars: map[string]string{"name": name},
		Body: admin.UpstreamKeyInput{Key: value},
	})
	if err != nil {
		return keysUnavailable(name, err)
	}
	switch a.Status {
	case http.StatusNoContent:
	case http.StatusConflict:
		return fmt.Errorf("credential %q: %w", name, ErrKeyType)
	case http.StatusBadRequest:
		return fmt.Errorf("credential %q: the admin server refuses the key", name)
	default:
		return keysUnavailable(name, fmt.Errorf("%w: status %d", installation.ErrUnavailable, a.Status))
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if e := k.entries[name]; e != nil {
		if e.fetch != nil {
			e.fetch.stale = true
		}
		e.key = ""
		k.forgetLocked(e)
		delete(k.entries, name)
	}
	return nil
}

// silentLocked writes one line when the admin server stops answering; an
// error line when it refuses this process.
func (k *RemoteKeys) silentLocked(now time.Time, err error) {
	if !k.away.IsZero() {
		return
	}
	k.away = now
	if k.o.Log == nil {
		return
	}
	line := k.o.Log.WarnE()
	var refused *installation.RefusedError
	if errors.As(err, &refused) {
		line = k.o.Log.ErrorE().Int("status", refused.Status)
	}
	line.Str("service", "admin_server").Str("route", http.MethodGet+" "+remoteKeyPath).
		Msg("gateway: the upstreams' keys cannot be read; those in hand are used up to 15 minutes")
}

// answeredLocked writes one line when it answers again.
func (k *RemoteKeys) answeredLocked(now time.Time) {
	if k.away.IsZero() {
		return
	}
	for_ := now.Sub(k.away)
	k.away = time.Time{}
	if k.o.Log != nil {
		k.o.Log.InfoE().Str("service", "admin_server").Int64("for_seconds", int64(for_/time.Second)).
			Msg("gateway: the upstreams' keys can be read again")
	}
}
