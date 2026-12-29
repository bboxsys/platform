package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/apicontract"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// KeyPrefix starts every gateway key, so authenticate can tell one from a
// platform token without a store read.
const KeyPrefix = "bgw_"

// Limits of the gateway keys.
const (
	// MaxKeysPerIdentity bounds the keys one identity holds.
	MaxKeysPerIdentity = 20
	// MaxKeyDays bounds expires_in_days.
	MaxKeyDays = 3650
	// MaxKeyName bounds a key's name, in characters.
	MaxKeyName = 64
)

// keySecretBytes is the randomness of a key; its base64url form (no
// padding) is keySecretChars long.
const (
	keySecretBytes = 32
	keySecretChars = 43
)

// keyTouchInterval is how stale last_used_at may get: a key's record is
// written at most this often by the requests it authenticates.
const keyTouchInterval = time.Minute

// Store keys: a key's record under the SHA-256 of its secret, and an index
// from its id to that hash.
const (
	keyPrefix   = "gateway_key:"
	keyIDPrefix = "gateway_key_id:"
)

// IsGatewayKey reports whether a bearer is a gateway key.
func IsGatewayKey(token string) bool {
	return strings.HasPrefix(token, KeyPrefix)
}

// keyRecord is a stored gateway key. The secret is never stored, only its
// hash, which is also the record's store key.
type keyRecord struct {
	ID       string `json:"id"`
	Hash     string `json:"hash"`
	Name     string `json:"name"`
	Identity string `json:"identity"`
	Account  string `json:"account"`
	// PublicKey is the creator's NATS public key: the key re-resolves the
	// identity through it on every request.
	PublicKey  string     `json:"public_key"`
	Kind       string     `json:"kind"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func (k keyRecord) expired(now time.Time) bool {
	return k.ExpiresAt != nil && !now.Before(*k.ExpiresAt)
}

func (k keyRecord) info() KeyInfo {
	return KeyInfo{ID: k.ID, Name: k.Name, Identity: k.Identity, Account: k.Account,
		CreatedAt: k.CreatedAt, ExpiresAt: k.ExpiresAt, LastUsedAt: k.LastUsedAt}
}

// KeyInfo is one gateway key as GET /api/v1/gateway/keys shows it: never
// the secret or its hash.
type KeyInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Identity string `json:"identity"`
	Account  string `json:"account"`
	// CreatedAt is when it was made; ExpiresAt, when set, when it stops
	// working; LastUsedAt is its last request, to the minute.
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// KeyInput is the body of POST /api/v1/gateway/keys.
type KeyInput struct {
	// Name says what the key is for: 1 to 64 printable characters.
	Name string `json:"name"`
	// ExpiresInDays is the key's life; 0 or absent is no expiry. At most
	// MaxKeyDays.
	ExpiresInDays int `json:"expires_in_days,omitempty"`
}

// KeyCreated is the answer of POST /api/v1/gateway/keys. Key is the
// secret, shown here and never again.
type KeyCreated struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Identity  string     `json:"identity"`
	Account   string     `json:"account"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Key       string     `json:"key"`
}

// KeyDeleted is the answer of DELETE /api/v1/gateway/keys/{id}.
type KeyDeleted struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

// keyHash is the store form of a secret: SHA-256, hex.
func keyHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// wellFormedKey reports whether token has the shape newKey gives, so a
// malformed bearer costs no store read.
func wellFormedKey(token string) bool {
	secret, ok := strings.CutPrefix(token, KeyPrefix)
	if !ok || len(secret) != keySecretChars {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(secret)
	return err == nil
}

// validKeyID accepts the ids newKey makes: 16 lower-case hex digits.
func validKeyID(id string) bool {
	if len(id) != 16 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

// newKey returns a fresh secret and a fresh id.
func newKey() (secret, id string, err error) {
	b := make([]byte, keySecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	idb := make([]byte, 8)
	if _, err := rand.Read(idb); err != nil {
		return "", "", err
	}
	return KeyPrefix + base64.RawURLEncoding.EncodeToString(b), hex.EncodeToString(idb), nil
}

// keyCaller resolves a gateway key to its caller. False for a key that
// is unknown, revoked or expired, or whose identity no longer exists; for
// a request whose account header names another account than the key's;
// and for a key of an account the gateway no longer trusts. The caller's
// kind and administrator rights are those its identity has now. away is
// true when whose the key is cannot be told now, which is no refusal.
func (s *Server) keyCaller(ctx context.Context, token string) (c Caller, ok, away bool) {
	var ids IdentityStore
	noted := &notedIdentities{IdentityStore: s.opts.IdentityStore}
	if s.opts.IdentityStore != nil {
		ids = noted
	}
	c, ok, err := s.readKeyCaller(ctx, token, ids)
	if !ok && errors.Is(errors.Join(err, noted.err), admin.ErrIdentitiesUnavailable) {
		return Caller{}, false, true
	}
	return c, ok, false
}

// readKeyCaller is keyCaller with the identities of ids. err is set when
// the key's record or its account could not be read, which says nothing
// about the key; a fault of ids is for ids to note (notedIdentities).
func (s *Server) readKeyCaller(ctx context.Context, token string, ids IdentityStore) (c Caller, ok bool, err error) {
	if !wellFormedKey(token) {
		return Caller{}, false, nil
	}
	hash := keyHash(token)
	var k keyRecord
	if err := s.st.GetOne(keyPrefix+hash, &k); err != nil {
		if !errors.Is(err, badger.ErrKeyNotFound) {
			s.Logger.ErrorE().Err(err).Msg("gateway: reading a key")
			return Caller{}, false, err
		}
		return Caller{}, false, nil
	}
	now := time.Now().UTC()
	if k.expired(now) {
		return Caller{}, false, nil
	}
	if a := admin.AccountIDFromContext(ctx); a != "" && a != k.Account {
		return Caller{}, false, nil
	}
	if err := s.trustAccount(k.Account); err != nil {
		return Caller{}, false, err
	}
	if !s.auth.IsPublicKeyTrusted(k.Account) {
		return Caller{}, false, nil
	}
	c, onRecord := identityCaller(ids, k.Account, k.PublicKey)
	if ids != nil {
		if !onRecord || c.Identity != k.Identity {
			return Caller{}, false, nil
		}
	} else {
		c = Caller{Account: k.Account, Identity: k.Identity, Kind: k.Kind}
	}
	c.KeyID = k.ID
	if k.LastUsedAt == nil || now.Sub(*k.LastUsedAt) >= keyTouchInterval {
		s.touchKey(hash, now)
	}
	return c, true, nil
}

// touchKey records a key's use. A key revoked meanwhile stays revoked.
func (s *Server) touchKey(hash string, now time.Time) {
	err := s.st.Update(func(tx *store.Tx) error {
		var k keyRecord
		if err := tx.GetJSON(keyPrefix+hash, &k); err != nil {
			return err
		}
		if k.LastUsedAt != nil && now.Sub(*k.LastUsedAt) < keyTouchInterval {
			return nil
		}
		k.LastUsedAt = &now
		return tx.PutJSON(keyPrefix+hash, k)
	})
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) && !errors.Is(err, badger.ErrConflict) {
		s.Logger.WarnE().Err(err).Msg("gateway: recording a key's use")
	}
}

func (s *Server) storedKeys() ([]keyRecord, error) {
	var ks []keyRecord
	if err := s.st.Get(keyPrefix, &ks); err != nil {
		return nil, err
	}
	sort.Slice(ks, func(i, j int) bool {
		if !ks[i].CreatedAt.Equal(ks[j].CreatedAt) {
			return ks[i].CreatedAt.Before(ks[j].CreatedAt)
		}
		return ks[i].ID < ks[j].ID
	})
	return ks, nil
}

// keysMu keeps two creates from both passing the limit; one process
// writes a gateway's store.
var keysMu sync.Mutex

// addKeyRoutes registers the gateway key routes.
func (s *Server) addKeyRoutes(handle routeHandle) {
	handle(http.MethodGet, adminBase+"/keys", s.noKey(s.handleKeys))
	handle(http.MethodPost, adminBase+"/keys", s.noKey(s.handleCreateKey))
	handle(http.MethodDelete, adminBase+"/keys/{id}", s.noKey(s.handleDeleteKey))
}

// noKey refuses a request authenticated with a gateway key: a key calls
// models and never manages keys.
func (s *Server) noKey(h func(http.ResponseWriter, *http.Request, Caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.callerFromRequest(w, r)
		if !ok {
			return
		}
		if c.KeyID != "" {
			writeError(w, http.StatusForbidden, errPermission, "a key cannot manage gateway keys; sign in")
			return
		}
		h(w, r, c)
	}
}

// handleKeys serves GET /api/v1/gateway/keys: every key for an
// administrator of the gateway's account, the caller's own for anyone
// else.
func (s *Server) handleKeys(w http.ResponseWriter, r *http.Request, c Caller) {
	ks, err := s.storedKeys()
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: listing keys")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its keys")
		return
	}
	all := s.gatewayAdmin(c)
	out := make([]KeyInfo, 0, len(ks))
	for _, k := range ks {
		if all || ownsKey(c, k) {
			out = append(out, k.info())
		}
	}
	writeList(w, r, out)
}

func ownsKey(c Caller, k keyRecord) bool {
	return k.Identity == c.Identity && k.Account == c.Account
}

// validKeyName accepts 1 to MaxKeyName printable characters.
func validKeyName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > MaxKeyName || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// handleCreateKey serves POST /api/v1/gateway/keys: a key for the
// caller's own identity, which must be an administrator or hold a grant.
func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request, c Caller) {
	if s.opts.IdentityStore != nil && c.Kind == CallerUnknown {
		writeError(w, http.StatusForbidden, errPermission, "an identity the gateway does not have on record cannot hold gateway keys")
		return
	}
	acc, err := s.accessOf(c)
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: reading grants")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its grants")
		return
	}
	if !acc.granted {
		writeError(w, http.StatusForbidden, errPermission, "this identity has no grant on the gateway")
		return
	}
	var in KeyInput
	if st := decodeBody(w, r, &in); st != 0 {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validKeyName(in.Name) {
		writeError(w, http.StatusBadRequest, errInvalid, "name must be 1 to 64 printable characters")
		return
	}
	if in.ExpiresInDays < 0 || in.ExpiresInDays > MaxKeyDays {
		writeError(w, http.StatusBadRequest, errInvalid, "expires_in_days must be 0 (no expiry) to 3650")
		return
	}
	secret, id, err := newKey()
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: making a key")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not make a key")
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	k := keyRecord{
		ID: id, Hash: keyHash(secret), Name: in.Name, Identity: c.Identity, Account: c.Account,
		PublicKey: admin.UserIDFromContext(r.Context()), Kind: c.Kind, CreatedAt: now,
	}
	if in.ExpiresInDays > 0 {
		t := now.AddDate(0, 0, in.ExpiresInDays)
		k.ExpiresAt = &t
	}
	log := func(outcome string) {
		s.Logger.InfoE().Str("identity", c.Identity).Str("keyID", id).Str("outcome", outcome).Msg("gateway: key create")
	}

	keysMu.Lock()
	defer keysMu.Unlock()
	ks, err := s.storedKeys()
	if err != nil {
		log("error")
		s.Logger.ErrorE().Err(err).Msg("gateway: listing keys")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not read its keys")
		return
	}
	held := 0
	for _, other := range ks {
		if ownsKey(c, other) {
			held++
		}
	}
	if held >= MaxKeysPerIdentity {
		log("limit")
		writeError(w, http.StatusConflict, errInvalid, "this identity already holds the most gateway keys allowed (20); revoke one first")
		return
	}
	err = s.st.Update(func(tx *store.Tx) error {
		if err := tx.PutJSON(keyPrefix+k.Hash, k); err != nil {
			return err
		}
		return tx.Put(keyIDPrefix+k.ID, []byte(k.Hash))
	})
	if err != nil {
		log("error")
		s.Logger.ErrorE().Err(err).Msg("gateway: storing a key")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not store the key")
		return
	}
	log("created")
	writeJSON(w, http.StatusCreated, KeyCreated{
		ID: k.ID, Name: k.Name, Identity: k.Identity, Account: k.Account,
		CreatedAt: k.CreatedAt, ExpiresAt: k.ExpiresAt, Key: secret,
	})
}

// handleDeleteKey serves DELETE /api/v1/gateway/keys/{id}: the key's
// owner or an administrator of the gateway's account revokes it. Someone
// else's key answers exactly as an unknown one.
func (s *Server) handleDeleteKey(w http.ResponseWriter, r *http.Request, c Caller) {
	id := mux.Vars(r)["id"]
	if !validKeyID(id) {
		// Not an id newKey makes, perhaps a secret pasted in its place:
		// never logged, by this handler or by the request line, which
		// names the route's template instead of the path.
		logger.LogPath(r, adminBase+"/keys/{id}")
		writeJSON(w, http.StatusOK, KeyDeleted{ID: id, Deleted: false})
		return
	}
	all := s.gatewayAdmin(c)
	deleted := false
	err := s.st.Update(func(tx *store.Tx) error {
		hash, err := tx.Get(keyIDPrefix + id)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		var k keyRecord
		if err := tx.GetJSON(keyPrefix+string(hash), &k); errors.Is(err, badger.ErrKeyNotFound) {
			return tx.Delete(keyIDPrefix + id)
		} else if err != nil {
			return err
		}
		if !all && !ownsKey(c, k) {
			return nil
		}
		if err := tx.Delete(keyPrefix + string(hash)); err != nil {
			return err
		}
		deleted = true
		return tx.Delete(keyIDPrefix + id)
	})
	outcome := "not_found"
	switch {
	case err != nil:
		outcome = "error"
	case deleted:
		outcome = "revoked"
	}
	s.Logger.InfoE().Str("identity", c.Identity).Str("keyID", id).Str("outcome", outcome).Msg("gateway: key revoke")
	if err != nil {
		s.Logger.ErrorE().Err(err).Msg("gateway: deleting a key")
		writeError(w, http.StatusInternalServerError, errInternal, "the gateway could not delete the key")
		return
	}
	writeJSON(w, http.StatusOK, KeyDeleted{ID: id, Deleted: deleted})
}

// keyOperations describes the gateway key routes.
func keyOperations() []apicontract.Operation {
	noKey := "A request authenticated with a gateway key answers 403: a key never manages keys. "
	return []apicontract.Operation{
		{
			Path: adminBase + "/keys", ID: "listGatewayKeys",
			Summary: "List gateway keys",
			Description: noKey + "Administrators of the gateway's account see every key, anyone else their own. " +
				"Never the secret.",
			Parameters:     apicontract.Paging(),
			ResponseSchema: apicontract.Schema[[]KeyInfo](),
		},
		{
			Method: http.MethodPost, Path: adminBase + "/keys", ID: "createGatewayKey",
			RequestSchema: apicontract.Schema[KeyInput](),
			Summary:       "Make a gateway key for the caller's own identity",
			Description: noKey + "Body {name, expires_in_days}: name 1 to 64 printable characters; expires_in_days 0 or absent " +
				"for no expiry, at most 3650. The caller must be an administrator or hold a grant. At most 20 keys per identity " +
				"(409 after). Answers 201 with key, the secret (bgw_...), shown only here. The key calls the model routes as its " +
				"identity, with the grants and administrator rights the identity has at the time of each call.",
			ResponseSchema: apicontract.Schema[KeyCreated](),
		},
		{
			Method: http.MethodDelete, Path: adminBase + "/keys/{id}", ID: "deleteGatewayKey",
			Summary: "Revoke a gateway key",
			Description: noKey + "The key's owner or an administrator of the gateway's account. " +
				"An unknown id and someone else's key both answer deleted: false.",
			ResponseSchema: apicontract.Schema[KeyDeleted](),
		},
	}
}
