package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// An API key is a long-lived, revocable bearer for one identity: a user's
// own, or a service's that an administrator made for a program. It is
// client.APIKeyPrefix and the base64url (no padding) of 32 random bytes,
// goes in Authorization: Bearer, and needs no X-Blackbox-AccountID: the key
// carries its account. Only the SHA-256 of the secret is stored.
//
// A key has the rights its identity has at each request and never more:
// the roles are read from the record, so a role taken away and an identity
// deleted count at once. A read-only key reads whatever its identity may
// write. No key passes for an administrator, and none is taken where a
// sign-in is required (client.Auth.BearerSession, BasicOrBearer): a key
// never mints a session, changes a password or makes another key.
//
// A key may name the services it is good at (SetAPIKeyServices): every other
// refuses it as one that is none.

// Limits of the API keys.
const (
	// MaxAPIKeysPerIdentity bounds the keys one identity holds.
	MaxAPIKeysPerIdentity = 20
	// MaxAPIKeyDays bounds expires_in_days.
	MaxAPIKeyDays = 3650
	// MaxAPIKeyName bounds a key's name, in characters.
	MaxAPIKeyName = 64
)

// apiKeySecretBytes is the randomness of a key; its base64url form (no
// padding) is apiKeySecretChars long.
const (
	apiKeySecretBytes = 32
	apiKeySecretChars = 43
)

// apiKeyTouchInterval is how stale last_used_at may get: a key's record is
// written at most this often by the requests it authenticates.
const apiKeyTouchInterval = time.Minute

// Store keys, unscoped (a key is found before its account is known): a
// key's record under the SHA-256 of its secret, and an index from its id to
// that hash. Neither holds a secret, so neither is a sealed kind.
const (
	apiKeyRecordPrefix = "apikey:"
	apiKeyIDPrefix     = "apikey_id:"
)

// apiKeyRecord is a stored API key. The secret is never stored, only its
// hash, which is also the record's store key.
type apiKeyRecord struct {
	ID   string `json:"id"`
	Hash string `json:"hash"`
	Name string `json:"name"`
	// Account and PublicKey are the identity the key acts as; Kind says
	// whether it is a user or a service, and Identity is its store id.
	Account   string `json:"account"`
	PublicKey string `json:"public_key"`
	Kind      string `json:"kind"`
	Identity  string `json:"identity"`
	// CreatedBy is the store id of the user who made the key: the holder
	// itself, or the administrator who made a service's.
	CreatedBy string `json:"created_by"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	// Services are the services the key is good at; none, as in every record
	// from before the field, is every service.
	Services   []string   `json:"services,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func (k apiKeyRecord) expired(now time.Time) bool {
	return k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)
}

func (k apiKeyRecord) view() APIKeyView {
	return APIKeyView{ID: k.ID, Name: k.Name, AccountID: k.Account, Identity: k.Identity, Kind: k.Kind,
		ReadOnly: k.ReadOnly, Services: k.Services, CreatedBy: k.CreatedBy, CreatedAt: k.CreatedAt, ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt}
}

// APIKeyView is one API key as the routes show it: never the secret or its
// hash.
type APIKeyView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	AccountID string `json:"account_id"`
	// Identity is the store id of the user or service the key acts as, and
	// Kind which of the two it is.
	Identity string `json:"identity"`
	Kind     string `json:"kind"`
	// ReadOnly: the key reads and writes nothing.
	ReadOnly bool `json:"read_only"`
	// Services are the services the key is good at, by the names GET
	// apikeys/services answers; left out for a key that is good everywhere.
	Services  []string `json:"services,omitempty"`
	CreatedBy string   `json:"created_by"`
	// ExpiresAt, when set, is when the key stops working; LastUsedAt is its
	// last request, to the minute.
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// APIKeyInput is the body of the routes that make a key.
type APIKeyInput struct {
	// Name says what the key is for: 1 to 64 printable characters.
	Name string `json:"name"`
	// ExpiresInDays is the key's life; 0 or absent is no expiry. At most
	// MaxAPIKeyDays.
	ExpiresInDays int `json:"expires_in_days,omitempty"`
	// ReadOnly makes a key that reads only.
	ReadOnly bool `json:"read_only,omitempty"`
	// Services makes a key that is good at these services alone, by the names
	// GET apikeys/services answers. Absent or empty is every service.
	Services []string `json:"services,omitempty"`
}

// APIKeyServices is the answer of GET /api/v1/apikeys/services.
type APIKeyServices struct {
	// Services are the names a key may be made for; none where the host named
	// none, and every key is good everywhere.
	Services []string `json:"services"`
	// Proposed is the one a console offers first, "" for none.
	Proposed string `json:"proposed,omitempty"`
}

// APIKeyCreated is the answer of the routes that make a key. Key is the
// secret, shown here and never again.
type APIKeyCreated struct {
	APIKeyView
	Key string `json:"key"`
}

// APIKeyDeleted is the answer of DELETE /api/v1/apikeys/{id}.
type APIKeyDeleted struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

// apiKeyHash is the store form of a secret: SHA-256, hex.
func apiKeyHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// wellFormedAPIKey reports whether secret has the shape newAPIKey gives, so
// a malformed bearer costs no store read.
func wellFormedAPIKey(secret string) bool {
	body, ok := strings.CutPrefix(secret, client.APIKeyPrefix)
	if !ok || len(body) != apiKeySecretChars {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil
}

// validAPIKeyID accepts the ids newAPIKey makes: 16 lower-case hex digits.
func validAPIKeyID(id string) bool {
	if len(id) != 16 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

// validAPIKeyName accepts 1 to MaxAPIKeyName printable characters.
func validAPIKeyName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > MaxAPIKeyName || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// newAPIKey returns a fresh secret and a fresh id.
func newAPIKey() (secret, id string, err error) {
	b := make([]byte, apiKeySecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	idb := make([]byte, 8)
	if _, err := rand.Read(idb); err != nil {
		return "", "", err
	}
	return client.APIKeyPrefix + base64.RawURLEncoding.EncodeToString(b), hex.EncodeToString(idb), nil
}

// LookupAPIKey resolves the secret of an API key (client.KeyLookup). False
// for one that is malformed, unknown, revoked or expired. Whether the
// identity is still on record and its account trusted is the bearer
// check's to ask. It records the use, at most once a minute per key.
func (s *Store) LookupAPIKey(secret string) (client.APIKey, bool) {
	k, ok, _ := s.ReadAPIKey(secret)
	return k, ok
}

// ReadAPIKey is LookupAPIKey that says when the key's record could not be
// read (client.KeyReader).
func (s *Store) ReadAPIKey(secret string) (key client.APIKey, ok bool, err error) {
	if !wellFormedAPIKey(secret) {
		return client.APIKey{}, false, nil
	}
	hash := apiKeyHash(secret)
	var k apiKeyRecord
	if err := s.GetOne(apiKeyRecordPrefix+hash, &k); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return client.APIKey{}, false, nil
		}
		if s.log != nil {
			s.log.ErrorE().Err(err).Msg("api keys: reading a key")
		}
		return client.APIKey{}, false, err
	}
	now := time.Now().UTC()
	if k.Hash != hash || k.ID == "" || k.expired(now) {
		return client.APIKey{}, false, nil
	}
	if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) >= apiKeyTouchInterval {
		s.touchAPIKey(hash, now)
	}
	return client.APIKey{ID: k.ID, AccountID: k.Account, PublicKey: k.PublicKey, ReadOnly: k.ReadOnly, Services: k.Services}, true, nil
}

// touchAPIKey records a key's use. A key revoked meanwhile stays revoked.
func (s *Store) touchAPIKey(hash string, now time.Time) {
	err := s.Update(func(tx *store.Tx) error {
		var k apiKeyRecord
		if err := tx.GetJSON(apiKeyRecordPrefix+hash, &k); err != nil {
			return err
		}
		if k.LastUsedAt != nil && now.Sub(*k.LastUsedAt) < apiKeyTouchInterval {
			return nil
		}
		k.LastUsedAt = &now
		return tx.PutJSON(apiKeyRecordPrefix+hash, k)
	})
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) && !errors.Is(err, badger.ErrConflict) && s.log != nil {
		s.log.WarnE().Err(err).Msg("api keys: recording a key's use")
	}
}

// apiKeys returns the stored keys keep takes, oldest first.
func (s *Store) apiKeys(keep func(apiKeyRecord) bool) ([]apiKeyRecord, error) {
	var all []apiKeyRecord
	if err := s.Get(apiKeyRecordPrefix, &all); err != nil {
		return nil, err
	}
	ks := all[:0]
	for _, k := range all {
		if keep(k) {
			ks = append(ks, k)
		}
	}
	sort.Slice(ks, func(i, j int) bool {
		if !ks[i].CreatedAt.Equal(ks[j].CreatedAt) {
			return ks[i].CreatedAt.Before(ks[j].CreatedAt)
		}
		return ks[i].ID < ks[j].ID
	})
	return ks, nil
}

// apiKeyPathLog is what the request line names for a revoke whose path
// segment is not a key id.
const apiKeyPathLog = "/api/v1/apikeys/{id}"

// apiKeysMu keeps two creates from both passing the limit; one process
// writes an admin store.
var apiKeysMu sync.Mutex

// errAPIKeyLimit is addAPIKey's error for an identity that holds the most
// keys allowed.
var errAPIKeyLimit = errors.New("api keys: the identity holds the most keys allowed")

// addAPIKey stores a new key for the identity k names and returns its
// secret, which nothing keeps.
func (s *Store) addAPIKey(k apiKeyRecord, expiresInDays int) (apiKeyRecord, string, error) {
	secret, id, err := newAPIKey()
	if err != nil {
		return k, "", err
	}
	k.ID, k.Hash = id, apiKeyHash(secret)
	k.CreatedAt = time.Now().UTC().Truncate(time.Second)
	if expiresInDays > 0 {
		t := k.CreatedAt.AddDate(0, 0, expiresInDays)
		k.ExpiresAt = &t
	}
	apiKeysMu.Lock()
	defer apiKeysMu.Unlock()
	held, err := s.apiKeys(func(o apiKeyRecord) bool { return o.Account == k.Account && o.PublicKey == k.PublicKey })
	if err != nil {
		return k, "", err
	}
	if len(held) >= MaxAPIKeysPerIdentity {
		return k, "", errAPIKeyLimit
	}
	err = s.Update(func(tx *store.Tx) error {
		if err := tx.PutJSON(apiKeyRecordPrefix+k.Hash, k); err != nil {
			return err
		}
		return tx.Put(apiKeyIDPrefix+k.ID, []byte(k.Hash))
	})
	if err != nil {
		return k, "", err
	}
	return k, secret, nil
}

// deleteAPIKey removes the key with the id when may says its record may be
// removed by the caller, and reports whether it did.
func (s *Store) deleteAPIKey(id string, may func(apiKeyRecord) bool) (bool, error) {
	deleted := false
	err := s.Update(func(tx *store.Tx) error {
		deleted = false
		hash, err := tx.Get(apiKeyIDPrefix + id)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		var k apiKeyRecord
		if err := tx.GetJSON(apiKeyRecordPrefix+string(hash), &k); errors.Is(err, badger.ErrKeyNotFound) {
			return tx.Delete(apiKeyIDPrefix + id)
		} else if err != nil {
			return err
		}
		if !may(k) {
			return nil
		}
		if err := tx.Delete(apiKeyRecordPrefix + string(hash)); err != nil {
			return err
		}
		deleted = true
		return tx.Delete(apiKeyIDPrefix + id)
	})
	return deleted, err
}

// DeleteAPIKeysOf removes the keys of one identity of the account, or of
// every identity of it when publicKey is "": what the deletion of a user,
// a service or an account calls. A key left behind authenticates nothing
// (its identity is not on record), so a failure here is logged by the
// caller and never stops the deletion.
func (s *Store) DeleteAPIKeysOf(accountID, publicKey string) (int, error) {
	if accountID == "" {
		return 0, nil
	}
	ks, err := s.apiKeys(func(k apiKeyRecord) bool {
		return k.Account == accountID && (publicKey == "" || k.PublicKey == publicKey)
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, k := range ks {
		ok, err := s.deleteAPIKey(k.ID, func(apiKeyRecord) bool { return true })
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// addAPIKeyHandlers registers the API key routes. Each takes a sign-in's
// token alone (BearerSession, RequireAdmin): a key never lists, makes or
// revokes keys. They are tagged Auth in openapi.json and denied to the
// assistant.
func (adminServer *AdminServer) addAPIKeyHandlers() {
	r, session := adminServer.Router, adminServer.auth.BearerSession
	admin := func(h http.HandlerFunc) http.HandlerFunc {
		return adminServer.auth.RequireAdmin(adminServer.AdminAccountID(), h)
	}
	r.HandleFunc("/api/v1/apikeys", session(adminServer.GetMyAPIKeys)).Methods("GET")
	r.HandleFunc("/api/v1/apikeys", session(adminServer.CreateMyAPIKey)).Methods("POST")
	r.HandleFunc("/api/v1/apikeys/services", session(adminServer.GetAPIKeyServices)).Methods("GET")
	r.HandleFunc("/api/v1/apikeys/{id}", session(adminServer.DeleteAPIKey)).Methods("DELETE")
	r.HandleFunc("/api/v1/accounts/me/apikeys", admin(adminServer.GetAccountAPIKeys)).Methods("GET")
	r.HandleFunc("/api/v1/services/{id}/apikeys", admin(adminServer.GetServiceAPIKeys)).Methods("GET")
	r.HandleFunc("/api/v1/services/{id}/apikeys", admin(adminServer.CreateServiceAPIKey)).Methods("POST")
}

// logAPIKey writes the one line of a key's making or revocation: who, the
// key's id and the outcome. Never the secret or its hash.
func (adminServer *AdminServer) logAPIKey(event string, c idCaller, keyID, outcome string) {
	adminServer.Logger.InfoE().Str("caller", c.ID).Str("keyID", keyID).Str("outcome", outcome).Msg("api key " + event)
}

// writeAPIKeys answers a list of keys.
func (adminServer *AdminServer) writeAPIKeys(w http.ResponseWriter, r *http.Request, keep func(apiKeyRecord) bool) {
	ks, err := adminServer.st.apiKeys(keep)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("api keys: listing")
		writeErrorJSON(w, http.StatusInternalServerError, "the keys could not be read")
		return
	}
	out := make([]APIKeyView, len(ks))
	for i, k := range ks {
		out[i] = k.view()
	}
	writeList(w, r, out, nil)
}

// GetMyAPIKeys serves GET /api/v1/apikeys: the caller's own keys.
func (adminServer *AdminServer) GetMyAPIKeys(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	adminServer.writeAPIKeys(w, r, func(k apiKeyRecord) bool { return k.Account == c.Account && k.PublicKey == c.PublicKey })
}

// AdminServiceKind is the admin server's name among the services of an API
// key: its endpoint kind.
const AdminServiceKind = endpointAdmin

// keyServices are the services an API key may name.
type keyServices struct {
	mu sync.RWMutex
	of APIKeyServices // replaced whole, its list never written to
}

func (k *keyServices) get() APIKeyServices {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.of
}

// SetAPIKeyServices names the services an API key may be made for
// (APIKeyInput.Services), each by its AuthConfig.Audience, and the admin
// server by AdminServiceKind; proposed, one of them or "", is what a console
// offers first. Without a call no key names any, and every key is good at
// every service. A key keeps what it names whatever is set later.
func (adminServer *AdminServer) SetAPIKeyServices(names []string, proposed string) error {
	for _, name := range names {
		if !audienceName.MatchString(name) {
			return errors.New("admin: the name of a service in an API key is lower-case letters, digits and underscores")
		}
	}
	if proposed != "" && !slices.Contains(names, proposed) {
		return errors.New("admin: the service proposed for an API key is none of those named")
	}
	k := &adminServer.keyServices
	k.mu.Lock()
	defer k.mu.Unlock()
	k.of = APIKeyServices{Services: slices.Clone(names), Proposed: proposed}
	return nil
}

// GetAPIKeyServices serves GET /api/v1/apikeys/services: what a key may
// name, for a user, who alone makes keys.
func (adminServer *AdminServer) GetAPIKeyServices(w http.ResponseWriter, r *http.Request) {
	if adminServer.callerOf(r).Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	out := adminServer.keyServices.get()
	if out.Services == nil {
		out.Services = []string{}
	}
	writeJSONBody(w, http.StatusOK, out)
}

// GetAccountAPIKeys serves GET /api/v1/accounts/me/apikeys: every key of
// the caller's account, or for a super administrator of the one
// ?account_id= names, its services' included.
func (adminServer *AdminServer) GetAccountAPIKeys(w http.ResponseWriter, r *http.Request) {
	account, ok := adminServer.targetAccount(w, r, adminServer.callerOf(r))
	if !ok {
		return
	}
	adminServer.writeAPIKeys(w, r, func(k apiKeyRecord) bool { return k.Account == account })
}

// apiKeyInput reads and checks the body of a create; it answers 400 itself.
func (adminServer *AdminServer) apiKeyInput(w http.ResponseWriter, r *http.Request) (APIKeyInput, bool) {
	var in APIKeyInput
	if !decodeJSONBody(w, r, 16<<10, &in) {
		return in, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validAPIKeyName(in.Name) {
		writeErrorJSON(w, http.StatusBadRequest, "name must be 1 to 64 printable characters")
		return in, false
	}
	if in.ExpiresInDays < 0 || in.ExpiresInDays > MaxAPIKeyDays {
		writeErrorJSON(w, http.StatusBadRequest, "expires_in_days must be 0 (no expiry) to 3650")
		return in, false
	}
	// A name nobody has would make a key that is good nowhere, or at a
	// service that takes the name later.
	named := adminServer.keyServices.get().Services
	slices.Sort(in.Services)
	in.Services = slices.Compact(in.Services)
	for _, s := range in.Services {
		if !slices.Contains(named, s) {
			writeErrorJSON(w, http.StatusBadRequest, "services must be names that GET apikeys/services answers")
			return in, false
		}
	}
	return in, true
}

// createAPIKey stores a key and answers it, its secret once.
func (adminServer *AdminServer) createAPIKey(w http.ResponseWriter, c idCaller, k apiKeyRecord, in APIKeyInput) {
	k.Name, k.ReadOnly, k.Services, k.CreatedBy = in.Name, in.ReadOnly, in.Services, c.ID
	k, secret, err := adminServer.st.addAPIKey(k, in.ExpiresInDays)
	switch {
	case errors.Is(err, errAPIKeyLimit):
		adminServer.logAPIKey("create", c, "", "limit")
		writeErrorJSON(w, http.StatusConflict, "this identity already holds the most API keys allowed (20); revoke one first")
		return
	case err != nil:
		adminServer.Logger.ErrorE().Err(err).Msg("api keys: storing a key")
		adminServer.logAPIKey("create", c, "", "error")
		writeErrorJSON(w, http.StatusInternalServerError, "the key could not be made")
		return
	}
	adminServer.logAPIKey("create", c, k.ID, "created")
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, http.StatusCreated, APIKeyCreated{APIKeyView: k.view(), Key: secret})
}

// CreateMyAPIKey serves POST /api/v1/apikeys: a key for the caller's own
// identity, a user's.
func (adminServer *AdminServer) CreateMyAPIKey(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	in, ok := adminServer.apiKeyInput(w, r)
	if !ok {
		return
	}
	adminServer.createAPIKey(w, c, apiKeyRecord{Account: c.Account, PublicKey: c.PublicKey, Kind: IdentityKindUser, Identity: c.ID}, in)
}

// serviceOfRoute finds the service {id} names in the account the caller
// administers; it answers itself when there is none.
func (adminServer *AdminServer) serviceOfRoute(w http.ResponseWriter, r *http.Request, c idCaller) (apiKeyRecord, bool) {
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		return apiKeyRecord{}, false
	}
	id := mux.Vars(r)["id"]
	svc, err := adminServer.st.GetServiceByID(account, id)
	if err != nil || svc == nil || svc.ID != id || svc.PublicKey == "" {
		writeErrorJSON(w, http.StatusNotFound, "service not found")
		return apiKeyRecord{}, false
	}
	return apiKeyRecord{Account: account, PublicKey: svc.PublicKey, Kind: IdentityKindService, Identity: svc.ID}, true
}

// GetServiceAPIKeys serves GET /api/v1/services/{id}/apikeys: the keys of
// one service, for an administrator of its account.
func (adminServer *AdminServer) GetServiceAPIKeys(w http.ResponseWriter, r *http.Request) {
	svc, ok := adminServer.serviceOfRoute(w, r, adminServer.callerOf(r))
	if !ok {
		return
	}
	adminServer.writeAPIKeys(w, r, func(k apiKeyRecord) bool { return k.Account == svc.Account && k.PublicKey == svc.PublicKey })
}

// CreateServiceAPIKey serves POST /api/v1/services/{id}/apikeys: a key for
// a program, held by a service identity and made by an administrator of
// its account. The service has no role: what the key may do is what the
// products grant that identity.
func (adminServer *AdminServer) CreateServiceAPIKey(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	svc, ok := adminServer.serviceOfRoute(w, r, c)
	if !ok {
		return
	}
	in, ok := adminServer.apiKeyInput(w, r)
	if !ok {
		return
	}
	adminServer.createAPIKey(w, c, svc, in)
}

// DeleteAPIKey serves DELETE /api/v1/apikeys/{id}: the key's holder, an
// administrator of its account or a super administrator revokes it.
// Someone else's key answers exactly as an unknown one.
func (adminServer *AdminServer) DeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	id := mux.Vars(r)["id"]
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	if !validAPIKeyID(id) {
		// Not an id newAPIKey makes, perhaps a secret pasted in its place:
		// never logged, by this handler or by the request line, which
		// names the route's template instead of the path.
		logger.LogPath(r, apiKeyPathLog)
		writeJSONBody(w, http.StatusOK, APIKeyDeleted{ID: id, Deleted: false})
		return
	}
	deleted, err := adminServer.st.deleteAPIKey(id, func(k apiKeyRecord) bool {
		return (k.Account == c.Account && k.PublicKey == c.PublicKey) || c.manages(k.Account)
	})
	outcome := "not_found"
	switch {
	case err != nil:
		outcome = "error"
	case deleted:
		outcome = "revoked"
	}
	adminServer.logAPIKey("revoke", c, id, outcome)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("api keys: deleting a key")
		writeErrorJSON(w, http.StatusInternalServerError, "the key could not be deleted")
		return
	}
	writeJSONBody(w, http.StatusOK, APIKeyDeleted{ID: id, Deleted: deleted})
}
