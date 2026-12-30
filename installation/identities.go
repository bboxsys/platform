package installation

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

// The cache of Identities. A deleted identity, a revoked session and a role
// taken away act within identityFresh, and within identityStale while the
// admin server does not answer.
const (
	// identityFresh is how long an answer is used without asking again.
	identityFresh = 10 * time.Second
	// identityStale is how old an answer may be that stands in for an admin
	// server that does not answer. "Nobody" never does.
	identityStale = 60 * time.Second
	// nobodyFresh is how long "nobody has this key" is used.
	nobodyFresh = 2 * time.Second
	// identityTimeout bounds one request.
	identityTimeout = 5 * time.Second
	// identityHoldOff is how long nothing is sent after a request that failed.
	identityHoldOff = time.Second
	// identityEntries bounds the cache; the oldest used goes first.
	identityEntries = 10000
	// identityBatch is the most keys or names of one request.
	identityBatch = 100
	// askingAPIKeys is how many questions of an API key are out at once; the
	// others wait their turn, which the addresses have one after the other
	// (turns). Anybody can send as many made-up keys as it likes, and each is
	// a request to the admin server: they share a few connections, and no
	// question of a token waits for them.
	askingAPIKeys = 32

	// maxAPIKeyLength bounds a credential that is sent as an API key.
	maxAPIKeyLength = 128

	resolvePath  = "/api/v1/identities/resolve"
	resolveRoute = "POST " + resolvePath
)

// Identities answers the bearer checks of a process without the admin's
// store. It is client.IdentityLookup, client.KeyResolver,
// client.CapabilityLookup, and has what a job list and a gateway ask.
//
// The process has checked a token's signature itself; what is asked, and
// sent, is the public key it names. An API key can be told by the admin
// server alone, so it is sent, in the body.
//
// An error that wraps client.ErrIdentitiesUnavailable says that nothing is
// known now: the answer to the caller is a 503. "Nobody" is never an error.
type Identities struct {
	o   ClientOptions
	log *logger.Logger
	now func() time.Time

	mu      sync.Mutex
	entries map[cacheKey]*list.Element // of *cacheEntry
	used    *list.List                 // the last used first
	flights map[cacheKey]*flight
	// keyTurns are those of the questions of an API key.
	keyTurns *turns
	// failedAt is when the last request that failed ended.
	failedAt time.Time
	// available is false once a request was not answered, until one is.
	available bool
	// told is the last failure the log has: "" while it answers.
	told string
}

var (
	_ client.IdentityLookup   = (*Identities)(nil)
	_ client.KeyResolver      = (*Identities)(nil)
	_ client.CapabilityLookup = (*Identities)(nil)

	_ client.RequestKeyResolver = (*Identities)(nil)
)

// IdentitiesOptions configure NewIdentities.
type IdentitiesOptions struct {
	AdminURL string
	Token    func() (string, error) // of an identity with identities.resolve
	Account  string                 // that identity's account
	Client   *http.Client
	Log      *logger.Logger
	Now      func() time.Time
}

// What a cache entry is of.
const (
	ofIdentity = iota
	ofAPIKey
	ofAccount
)

// cacheKey names an entry: an identity by account and public key, an API key
// by the SHA-256 of its secret, never the secret, an account by its id.
type cacheKey struct {
	of      int
	account string
	key     string
}

// cacheEntry is an answer. found is false for "nobody".
type cacheEntry struct {
	key     cacheKey
	found   bool
	id      client.ResolvedIdentity
	account client.ResolvedAccount
	// at is when its request was sent: what changed since is not in it.
	at time.Time
}

// flight is a request that runs; done is closed when entries or err is set.
type flight struct {
	done    chan struct{}
	entries map[cacheKey]cacheEntry
	err     error
}

// NewIdentities is an error without AdminURL or Token.
func NewIdentities(o IdentitiesOptions) (*Identities, error) {
	if o.AdminURL == "" {
		return nil, errors.New("installation: identities: the admin server's address is required")
	}
	if o.Token == nil {
		return nil, errors.New("installation: identities: a token is required")
	}
	if _, err := (Call{Method: http.MethodPost, Path: resolvePath}).target(o.AdminURL); err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Identities{
		o:         ClientOptions{BaseURL: o.AdminURL, Token: o.Token, Account: o.Account, Client: o.Client},
		log:       o.Log,
		now:       o.Now,
		entries:   map[cacheKey]*list.Element{},
		used:      list.New(),
		flights:   map[cacheKey]*flight{},
		keyTurns:  newTurns(askingAPIKeys),
		available: true,
	}, nil
}

// GetUserByPublicKey answers what the admin's store does: a user, or an
// agent or a service folded into a user.User without an e-mail, or an empty
// user when nobody has the key. Seed and claims are empty.
func (i *Identities) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	id, ok, err := i.identity(accountID, publicKey)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &user.User{}, nil
	}
	u := &user.User{UserBase: user.UserBase{ID: id.ID, AccountID: id.AccountID, PublicKey: id.PublicKey,
		Roles: append([]string(nil), id.Roles...), TokensValidAfter: id.TokensValidAfter},
		FirstName: id.FirstName, LastName: id.LastName}
	// The e-mail is what makes a person of an identity.
	if id.Kind == client.IdentityKindUser {
		u.Email = id.Email
	}
	return u, nil
}

// ResolveAPIKey says whose an API key is: false for one that is malformed,
// unknown, revoked, expired, or whose identity is gone. The key is kept
// nowhere and is in no error.
func (i *Identities) ResolveAPIKey(secret string) (client.APIKey, bool, error) {
	return i.resolveAPIKey("", secret)
}

// ResolveRequestAPIKey is ResolveAPIKey for the key that came with r. Where
// questions wait, those of one address (addressOf) wait behind each other and
// not in front of another's.
func (i *Identities) ResolveRequestAPIKey(r *http.Request, secret string) (client.APIKey, bool, error) {
	return i.resolveAPIKey(addressOf(r), secret)
}

func (i *Identities) resolveAPIKey(address, secret string) (client.APIKey, bool, error) {
	if !sendableAPIKey(secret) {
		return client.APIKey{}, false, nil
	}
	sum := sha256.Sum256([]byte(secret))
	key := cacheKey{of: ofAPIKey, key: string(sum[:])}
	got, err := i.get([]cacheKey{key}, func([]cacheKey) (map[cacheKey]cacheEntry, error) {
		a, err := i.askAPIKey(address, secret)
		if err != nil || len(a.Identities) == 0 {
			return nil, err
		}
		id := a.Identities[0]
		if len(a.Identities) > 1 || !known(id) || id.KeyID == "" {
			return nil, i.unusable()
		}
		return map[cacheKey]cacheEntry{key: {found: true, id: id}}, nil
	})
	if err != nil || !got[key].found {
		return client.APIKey{}, false, err
	}
	id := got[key].id
	return client.APIKey{ID: id.KeyID, AccountID: id.AccountID, PublicKey: id.PublicKey, ReadOnly: id.ReadOnly, Services: id.KeyServices}, true, nil
}

// HasCapability says whether a service identity holds a capability.
func (i *Identities) HasCapability(accountID, publicKey, capability string) (bool, error) {
	id, ok, err := i.identity(accountID, publicKey)
	return ok && id.Kind == client.IdentityKindService && slices.Contains(id.Capabilities, capability), err
}

// IdentitiesByPublicKey names the identities of the account the keys are of.
// A key nobody has is absent from the answer.
func (i *Identities) IdentitiesByPublicKey(accountID string, keys []string) (map[string]client.IdentityName, error) {
	found, err := i.identities(accountID, keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]client.IdentityName, len(found))
	for k, id := range found {
		out[k] = client.IdentityName{Kind: id.Kind, Name: id.Name}
	}
	return out, nil
}

// errNoAccount is GetAccountByID's answer for an account that is not there.
var errNoAccount = fmt.Errorf("installation: %w", client.ErrNoAccount)

// GetAccountByID returns an account, with its id and name alone. One that
// does not exist is an error that wraps client.ErrNoAccount and never
// ErrIdentitiesUnavailable.
func (i *Identities) GetAccountByID(id string) (user.Account, error) {
	if id == "" {
		return user.Account{}, errNoAccount
	}
	key := cacheKey{of: ofAccount, account: id}
	got, err := i.get([]cacheKey{key}, func([]cacheKey) (map[cacheKey]cacheEntry, error) {
		a, err := i.ask(client.ResolveRequest{AccountID: id})
		if err != nil || a.Account == nil {
			return nil, err
		}
		if a.Account.ID != id {
			return nil, i.unusable()
		}
		return map[cacheKey]cacheEntry{key: {found: true, account: *a.Account}}, nil
	})
	if err != nil {
		return user.Account{}, err
	}
	if !got[key].found {
		return user.Account{}, errNoAccount
	}
	a := got[key].account
	return user.Account{ID: a.ID, Name: a.Name, PublicKey: a.ID}, nil
}

// Services answers name to public key, never cached: whose key a request is
// signed with is asked when it matters. A name no service of the account has
// is absent.
func (i *Identities) Services(accountID string, names []string) (map[string]string, error) {
	want := distinct(names)
	out := make(map[string]string, len(want))
	if accountID == "" {
		return out, nil
	}
	for part := range slices.Chunk(want, identityBatch) {
		i.mu.Lock()
		held := i.holdsOff(i.now())
		i.mu.Unlock()
		if held {
			return nil, errHeldOff
		}
		a, err := i.ask(client.ResolveRequest{AccountID: accountID, Services: part})
		if err != nil {
			return nil, err
		}
		for _, id := range a.Identities {
			if known(id) && id.Kind == client.IdentityKindService && id.AccountID == accountID && slices.Contains(part, id.Name) {
				out[id.Name] = id.PublicKey
			}
		}
	}
	return out, nil
}

// Available reports whether the last request was answered.
func (i *Identities) Available() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.available
}

// identity finds one identity.
func (i *Identities) identity(accountID, publicKey string) (client.ResolvedIdentity, bool, error) {
	found, err := i.identities(accountID, []string{publicKey})
	id, ok := found[publicKey]
	return id, ok, err
}

// identities finds the identities of an account by public key. What could
// be no key of an account is nobody's without a request.
func (i *Identities) identities(accountID string, publicKeys []string) (map[string]client.ResolvedIdentity, error) {
	out := map[string]client.ResolvedIdentity{}
	if accountID == "" {
		return out, nil
	}
	var keys []cacheKey
	for _, k := range distinct(publicKeys) {
		if nkeys.IsValidPublicUserKey(k) {
			keys = append(keys, cacheKey{of: ofIdentity, account: accountID, key: k})
		}
	}
	got, err := i.get(keys, func(missing []cacheKey) (map[cacheKey]cacheEntry, error) {
		entries := make(map[cacheKey]cacheEntry, len(missing))
		for part := range slices.Chunk(missing, identityBatch) {
			names := make([]string, len(part))
			for n, k := range part {
				names[n] = k.key
			}
			a, err := i.ask(client.ResolveRequest{AccountID: accountID, PublicKeys: names})
			if err != nil {
				return nil, err
			}
			for _, id := range a.Identities {
				if known(id) && id.AccountID == accountID {
					// What was not asked is not looked at (get).
					entries[cacheKey{of: ofIdentity, account: accountID, key: id.PublicKey}] = cacheEntry{found: true, id: id}
				}
			}
		}
		return entries, nil
	})
	if err != nil {
		return nil, err
	}
	for k, e := range got {
		if e.found {
			out[k.key] = e.id
		}
	}
	return out, nil
}

// get answers every key from the cache, or from one request for those that
// have to be asked (ask, which leaves out what is nobody's). A key somebody
// is asking for already is waited for. An error means that at least one key
// has no answer that may be used.
func (i *Identities) get(keys []cacheKey, ask func(missing []cacheKey) (map[cacheKey]cacheEntry, error)) (map[cacheKey]cacheEntry, error) {
	out := make(map[cacheKey]cacheEntry, len(keys))
	waits := map[cacheKey]*flight{}
	var mine []cacheKey
	i.mu.Lock()
	now := i.now()
	for _, k := range keys {
		if e, ok := i.cached(k, now, false); ok {
			out[k] = e
		} else if f := i.flights[k]; f != nil {
			waits[k] = f
		} else {
			mine = append(mine, k)
		}
	}
	if len(mine) > 0 && i.holdsOff(now) {
		for _, k := range mine {
			e, ok := i.cached(k, now, true)
			if !ok {
				i.mu.Unlock()
				return nil, errHeldOff
			}
			out[k] = e
		}
		mine = nil
	}
	if len(mine) > 0 {
		f := &flight{done: make(chan struct{}), err: errAskedNobody}
		for _, k := range mine {
			i.flights[k], waits[k] = f, f
		}
		i.mu.Unlock()
		i.fly(f, mine, now, ask)
	} else {
		i.mu.Unlock()
	}
	for k, f := range waits {
		<-f.done
		if f.err == nil {
			out[k] = f.entries[k]
			continue
		}
		i.mu.Lock()
		e, ok := i.cached(k, i.now(), true)
		i.mu.Unlock()
		if !ok {
			return nil, f.err
		}
		out[k] = e
	}
	return out, nil
}

// fly runs a flight's request, sent at now, and keeps its answers.
func (i *Identities) fly(f *flight, keys []cacheKey, now time.Time, ask func([]cacheKey) (map[cacheKey]cacheEntry, error)) {
	defer func() {
		i.mu.Lock()
		for _, k := range keys {
			delete(i.flights, k)
			if f.err == nil {
				i.keep(f.entries[k])
			}
		}
		i.mu.Unlock()
		close(f.done)
	}()
	answers, err := ask(keys)
	if err != nil {
		f.err = err
		return
	}
	f.entries = make(map[cacheKey]cacheEntry, len(keys))
	for _, k := range keys {
		e := answers[k]
		e.key, e.at = k, now
		f.entries[k] = e
	}
	f.err = nil
}

// cached returns the entry of a key that may be used at now: a fresh one,
// or with stale also somebody younger than identityStale. i.mu is held.
func (i *Identities) cached(k cacheKey, now time.Time, stale bool) (cacheEntry, bool) {
	el := i.entries[k]
	if el == nil {
		return cacheEntry{}, false
	}
	e := *el.Value.(*cacheEntry)
	limit := nobodyFresh
	switch {
	case e.found && stale:
		limit = identityStale
	case e.found:
		limit = identityFresh
	}
	// A clock set back makes an entry of the future, which is asked again.
	if age := now.Sub(e.at); age < 0 || age >= limit {
		return cacheEntry{}, false
	}
	if !unknownAPIKey(e) {
		i.used.MoveToFront(el)
	}
	return e, true
}

// unknownAPIKey reports whether an entry is of an API key nobody has. Anybody
// can make those up, as many as they like, so they are the first to leave the
// cache and take the place of nobody in it.
func unknownAPIKey(e cacheEntry) bool { return e.key.of == ofAPIKey && !e.found }

// keep puts an answer into the cache. i.mu is held.
func (i *Identities) keep(e cacheEntry) {
	if el := i.entries[e.key]; el != nil {
		i.used.Remove(el)
	}
	if unknownAPIKey(e) {
		i.entries[e.key] = i.used.PushBack(&e)
	} else {
		i.entries[e.key] = i.used.PushFront(&e)
	}
	for i.used.Len() > identityEntries {
		last := i.used.Back()
		delete(i.entries, last.Value.(*cacheEntry).key)
		i.used.Remove(last)
	}
}

// holdsOff reports whether nothing is sent at now, since a request has just
// failed. i.mu is held.
func (i *Identities) holdsOff(now time.Time) bool {
	since := now.Sub(i.failedAt)
	return !i.failedAt.IsZero() && since >= 0 && since < identityHoldOff
}

var (
	// errHeldOff is no answer without a request: one has just failed.
	errHeldOff = fmt.Errorf("%w: %w", client.ErrIdentitiesUnavailable, ErrUnavailable)
	// errAskedNobody is the error of a request that ended without a word.
	errAskedNobody = fmt.Errorf("%w: %s", client.ErrIdentitiesUnavailable, "the request ended early")
)

// ask sends one question. Every error wraps ErrIdentitiesUnavailable and
// names the route and a status, never what was asked.
func (i *Identities) ask(q client.ResolveRequest) (client.ResolveAnswer, error) {
	a, err := Send(context.Background(), i.o, Call{Method: http.MethodPost, Path: resolvePath, Body: q, Timeout: identityTimeout})
	if err != nil {
		reason := "no answer"
		if refused := (*RefusedError)(nil); errors.As(err, &refused) {
			reason = "refused " + strconv.Itoa(refused.Status)
		}
		i.failed(reason, err)
		return client.ResolveAnswer{}, fmt.Errorf("%w: %w", client.ErrIdentitiesUnavailable, err)
	}
	switch a.Status {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		// An earlier admin server says so about one API key: the other
		// questions go on.
		i.answered()
		return client.ResolveAnswer{}, fmt.Errorf("%w: %s: status %d", client.ErrIdentitiesUnavailable, resolveRoute, a.Status)
	default:
		err := fmt.Errorf("%w: %s: status %d", client.ErrIdentitiesUnavailable, resolveRoute, a.Status)
		i.failed("status "+strconv.Itoa(a.Status), err)
		return client.ResolveAnswer{}, err
	}
	var out client.ResolveAnswer
	if err := a.Decode(&out); err != nil || out.Identities == nil {
		return client.ResolveAnswer{}, i.unusable()
	}
	i.answered()
	return out, nil
}

// askAPIKey is ask for an API key, once it is this question's turn. One whose
// turn comes while nothing is sent is not sent either: those that wait would
// each wait for an admin server that does not answer.
func (i *Identities) askAPIKey(address, secret string) (client.ResolveAnswer, error) {
	i.keyTurns.take(address)
	defer i.keyTurns.give()
	i.mu.Lock()
	held := i.holdsOff(i.now())
	i.mu.Unlock()
	if held {
		return client.ResolveAnswer{}, errHeldOff
	}
	return i.ask(client.ResolveRequest{APIKey: secret})
}

// unusable is the failure of an answer that does not fit its question: it is
// no answer, and never "nobody".
func (i *Identities) unusable() error {
	err := fmt.Errorf("%w: %w: %s: the answer does not fit the question", client.ErrIdentitiesUnavailable, ErrUnavailable, resolveRoute)
	i.failed("not usable", err)
	return err
}

// failed notes a request that was not answered, and writes one line when
// that begins or its reason changes.
func (i *Identities) failed(reason string, err error) {
	i.mu.Lock()
	i.failedAt = i.now()
	i.available = false
	tell := i.told != reason
	i.told = reason
	i.mu.Unlock()
	if !tell || i.log == nil {
		return
	}
	i.log.ErrorE().Err(err).Str("service", "admin_server").Str("route", resolveRoute).
		Msg("identities: the admin server does not say whose a sign-in is; requests answer 503 once the cache runs out")
}

// answered notes a request that was, and writes one line when it is the
// first after a failure.
func (i *Identities) answered() {
	i.mu.Lock()
	i.failedAt = time.Time{}
	i.available = true
	tell := i.told != ""
	i.told = ""
	i.mu.Unlock()
	if tell && i.log != nil {
		i.log.InfoE().Str("service", "admin_server").Str("route", resolveRoute).Msg("identities: the admin server answers again")
	}
}

// known reports whether an identity of an answer can be used: of a kind
// there is, with its account and key.
func known(id client.ResolvedIdentity) bool {
	switch id.Kind {
	case client.IdentityKindUser, client.IdentityKindAgent, client.IdentityKindService:
		return id.AccountID != "" && id.PublicKey != ""
	}
	return false
}

// sendableAPIKey reports whether a credential can be an API key: its prefix
// and base64url characters, of a bounded length. Anything else is nobody's
// and is not sent.
func sendableAPIKey(secret string) bool {
	if !client.IsAPIKey(secret) || len(secret) > maxAPIKeyLength || len(secret) == len(client.APIKeyPrefix) {
		return false
	}
	for _, c := range []byte(secret) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// distinct is the list without repeats and empty words, in its order.
func distinct(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
