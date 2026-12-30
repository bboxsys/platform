package admin

import (
	"encoding/json"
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
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// Whose a credential is (docs/INSTALLATION.md), for a process without this
// store: it has checked a token's signature itself and asks by the public
// key the token names. An API key can be told here alone, so it is sent, in
// the body. What is not on record is left out of the answer, which is the
// only way "nobody" is said: an unknown key, a revoked one, an expired one
// and one whose identity is gone answer the same bytes.

const (
	// maxResolved bounds the keys or names of one request.
	maxResolved = 100
	// resolveBodyLimit bounds a request's body.
	resolveBodyLimit = 32 << 10
	// resolveLogEvery is how often a caller's counts are logged.
	resolveLogEvery = time.Minute
	// manyUnknownAPIKeys is from how many API keys nobody has, asked by one
	// caller between two lines, a second line says so. Nothing is refused for
	// it: a key is 256 random bits, so none is found by asking, and one nobody
	// has is the cheapest answer of the route, a single read of a hash that is
	// not there.
	manyUnknownAPIKeys = 300
)

// identityResolves is what the resolve route keeps, in memory: per caller a
// count, logged once a minute.
type identityResolves struct {
	mu      sync.Mutex
	callers map[string]*resolveCaller
	timer   *time.Timer
	closed  bool
}

// resolveCaller counts the keys and names of a caller since its last line,
// and the API keys among them that nobody has.
type resolveCaller struct{ asked, found, unknownKeys int }

// count adds a request to the caller's next line; write is called with the
// counts of a minute.
func (c *identityResolves) count(name string, asked, found, unknownKeys int, write func(caller string, n resolveCaller)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.callers == nil {
		c.callers = map[string]*resolveCaller{}
	}
	rc := c.callers[name]
	if rc == nil {
		rc = &resolveCaller{}
		c.callers[name] = rc
	}
	rc.asked += asked
	rc.found += found
	rc.unknownKeys += unknownKeys
	if c.timer == nil && !c.closed {
		c.timer = time.AfterFunc(resolveLogEvery, func() { c.flush(write) })
	}
}

// flush writes one line for each caller that asked.
func (c *identityResolves) flush(write func(caller string, n resolveCaller)) {
	lines := map[string]resolveCaller{}
	c.mu.Lock()
	c.timer = nil
	for name, rc := range c.callers {
		if rc.asked > 0 {
			lines[name] = *rc
		}
		*rc = resolveCaller{}
	}
	c.mu.Unlock()
	for name, n := range lines {
		write(name, n)
	}
}

// close ends the lines. Called before the store closes.
func (c *identityResolves) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

// logResolved is the line of a minute: a caller and its counts, never what
// it asked.
func (adminServer *AdminServer) logResolved(caller string, n resolveCaller) {
	adminServer.Logger.InfoE().Str("caller", caller).Int("asked", n.asked).Int("found", n.found).Msg("identities resolved")
	if n.unknownKeys >= manyUnknownAPIKeys {
		adminServer.Logger.WarnE().Str("caller", caller).Int("unknown", n.unknownKeys).Msg("identities: many unknown API keys asked")
	}
}

// ResolveIdentities serves POST /api/v1/identities/resolve for the holders
// of identities.resolve (RequireCapability): whose a public key, an API key
// or a service's name is. One question a request: account_id with
// public_keys, account_id with services, api_key, or account_id alone for
// the account.
func (adminServer *AdminServer) ResolveIdentities(w http.ResponseWriter, r *http.Request) {
	var in client.ResolveRequest
	if !decodeJSONBody(w, r, resolveBodyLimit, &in) {
		return
	}
	byKey, byName := len(in.PublicKeys) > 0, len(in.Services) > 0
	if (in.APIKey == "") == (in.AccountID == "") || (in.APIKey != "" && (byKey || byName)) || (byKey && byName) {
		writeErrorJSON(w, http.StatusBadRequest, "ask one question: account_id with public_keys or services, or api_key")
		return
	}
	if len(in.PublicKeys) > maxResolved || len(in.Services) > maxResolved {
		writeErrorJSON(w, http.StatusBadRequest, "ask for at most "+strconv.Itoa(maxResolved)+" at once")
		return
	}
	caller := UserIDFromContext(r.Context())
	var out client.ResolveAnswer
	var err error
	asked, unknown := len(in.PublicKeys)+len(in.Services), 0
	if in.APIKey != "" {
		asked = 1
		out, err = adminServer.st.resolveAPIKey(in.APIKey)
		if err == nil && len(out.Identities) == 0 {
			unknown = 1
		}
	} else {
		out, err = adminServer.st.resolveInAccount(in)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("identities: the store could not be read")
		writeErrorJSON(w, http.StatusInternalServerError, "the identities could not be read")
		return
	}
	adminServer.resolves.count(caller, asked, len(out.Identities), unknown, adminServer.logResolved)
	logger.LogCounted(r) // logResolved writes how many
	if out.Identities == nil {
		out.Identities = []client.ResolvedIdentity{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, http.StatusOK, out)
}

// resolveAPIKey answers whose an API key is, with the account of an
// identity that is there and nothing at all otherwise. An error is a store
// that could not be read, which says nothing of the key.
func (s *Store) resolveAPIKey(secret string) (client.ResolveAnswer, error) {
	key, ok, err := s.ReadAPIKey(secret)
	if err != nil {
		return client.ResolveAnswer{}, errors.New("an API key's record could not be read")
	}
	if !ok {
		return client.ResolveAnswer{}, nil
	}
	out, err := s.resolveInAccount(client.ResolveRequest{AccountID: key.AccountID, PublicKeys: []string{key.PublicKey}})
	if err != nil || len(out.Identities) == 0 {
		return client.ResolveAnswer{}, err
	}
	id := &out.Identities[0]
	id.KeyID, id.ReadOnly, id.KeyServices = key.ID, key.ReadOnly, key.Services
	// A key never has a capability, though its identity may.
	id.Capabilities = []string{}
	return out, nil
}

// resolveInAccount answers the account and, of the keys or names asked, the
// identities on record, in the order asked.
func (s *Store) resolveInAccount(in client.ResolveRequest) (client.ResolveAnswer, error) {
	var out client.ResolveAnswer
	exists, err := s.AccountExists(in.AccountID)
	if err != nil {
		return out, errors.New("the account could not be read")
	}
	if !exists {
		return out, nil
	}
	account, err := s.GetAccountByID(in.AccountID)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return out, nil
	}
	if err != nil {
		return out, errors.New("the account could not be read")
	}
	out.Account = &client.ResolvedAccount{ID: account.ID, Name: account.Name}
	wanted, kinds, field := in.PublicKeys, []string{IdentityKindUser, IdentityKindAgent, IdentityKindService}, "publicKey"
	if len(in.Services) > 0 {
		wanted, kinds, field = in.Services, []string{IdentityKindService}, "name"
	}
	left := make(map[string]bool, len(wanted))
	for _, w := range wanted {
		if w != "" {
			left[w] = true
		}
	}
	found := make(map[string]client.ResolvedIdentity, len(left))
	// A key a user has is the user's, else an agent's, else a service's, as
	// GetUserByPublicKey finds them.
	for _, kind := range kinds {
		if len(left) == 0 {
			break
		}
		if err := s.resolveKind(in.AccountID, kind, field, left, found); err != nil {
			return client.ResolveAnswer{}, fmt.Errorf("the %ss of the account could not be read", kind)
		}
	}
	for _, w := range wanted {
		if id, ok := found[w]; ok {
			out.Identities = append(out.Identities, id)
			delete(found, w)
		}
	}
	return out, nil
}

// resolveKind moves from left to found the wanted words that are the field
// of a record of the kind. It opens no sealed value of a record nobody asked
// for, and keeps none of any.
func (s *Store) resolveKind(accountID, kind, field string, left map[string]bool, found map[string]client.ResolvedIdentity) error {
	prefix, err := scopedRecordPrefix(accountID, kind)
	if err != nil {
		return err
	}
	match := func(raw []byte) string {
		var m map[string]json.RawMessage
		var got string
		if json.Unmarshal(raw, &m) != nil || json.Unmarshal(m[field], &got) != nil || !left[got] {
			return ""
		}
		return got
	}
	if len(left) == 1 {
		// The common question: a record without the word is not decoded.
		for w := range left {
			is := fieldIs(field, w)
			match = func(raw []byte) string {
				if is(raw) {
					return w
				}
				return ""
			}
		}
	}
	failed, failedKey := 0, ""
	err = s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, raw []byte) error {
			word := match(raw)
			if word == "" {
				return nil
			}
			// A record whose sealed values do not open is no identity: it is
			// refused in this process too.
			if _, err := s.openRecord(key, raw); err != nil {
				failed++
				failedKey = key
				return nil
			}
			id, err := s.resolvedIdentity(accountID, kind, raw)
			if err != nil {
				return err
			}
			found[word] = id
			delete(left, word)
			if len(left) == 0 {
				return store.ErrStop
			}
			return nil
		})
	})
	if failed > 0 {
		s.logSealFailure(failedKey, failed)
	}
	return err
}

// resolvedIdentity is what the route tells of a stored record.
func (s *Store) resolvedIdentity(accountID, kind string, raw []byte) (client.ResolvedIdentity, error) {
	var base user.UserBase
	id := client.ResolvedIdentity{Kind: kind}
	switch kind {
	case IdentityKindUser:
		var u user.User
		if err := json.Unmarshal(raw, &u); err != nil {
			return id, err
		}
		base = u.UserBase
		id.Email, id.Name, id.FirstName, id.LastName = u.Email, UserDisplayName(&u), u.FirstName, u.LastName
		if base.ID == "" {
			base.ID = accountID + ":" + u.Email
		}
	case IdentityKindAgent:
		var a user.Agent
		if err := json.Unmarshal(raw, &a); err != nil {
			return id, err
		}
		base = a.UserBase
		id.Name, id.FirstName = a.DisplayName(), a.Hostname
	case IdentityKindService:
		var sv user.Service
		if err := json.Unmarshal(raw, &sv); err != nil {
			return id, err
		}
		base = sv.UserBase
		id.Name, id.FirstName = sv.Name, sv.Name
	}
	// The account is the record's scope, whatever the record says.
	id.AccountID, id.PublicKey, id.ID = accountID, base.PublicKey, base.ID
	id.TokensValidAfter = base.TokensValidAfter
	id.Roles, id.Capabilities = slices.Clone(base.Roles), []string{}
	if id.Roles == nil {
		id.Roles = []string{}
	}
	if kind == IdentityKindService {
		if p, ok := s.processIdentity(accountID, base.PublicKey); ok && p.Service == id.Name && len(p.Capabilities) > 0 {
			id.Capabilities = slices.Clone(p.Capabilities)
		}
	}
	return id, nil
}
