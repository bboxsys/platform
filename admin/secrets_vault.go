package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// The secrets vault: docs/AGENT_PAIRING_AND_SECRETS.md. Values are sealed
// with the store's secrets key and never written to a log, an error, a
// list view or an audit record. Only a granted identity reads them.

// DefaultSecretOverlap is how long an earlier version of a secret stays
// readable after a new one is written.
const DefaultSecretOverlap = 24 * time.Hour

const (
	secretPrefix        = "secret"
	secretVersionPrefix = "secretversion"
	secretGrantPrefix   = "secretgrant"
	secretAuditPrefix   = "secretaudit"

	// SecretAuditRetention is how long audit records are kept.
	SecretAuditRetention = 90 * 24 * time.Hour
	// SubjectSecretRotated prefixes the rotation notice, published in the
	// secret's account as secrets.rotated.{name}.
	SubjectSecretRotated = "secrets.rotated."

	maxSecretValues      = 16
	maxSecretValueBytes  = 64 << 10
	maxSecretDescription = 1024
	secretBodyLimit      = 2 << 20
	defaultAuditLimit    = 100
	maxAuditLimit        = 1000
	errSecretNotFound    = "secret not found"
)

// Audit actions and outcomes.
const (
	SecretActionRead   = "read"
	SecretActionWrite  = "write"
	SecretActionGrant  = "grant"
	SecretActionRevoke = "revoke"
	SecretActionDelete = "delete"

	SecretOutcomeOK       = "ok"
	SecretOutcomeDenied   = "denied"
	SecretOutcomeNotFound = "not_found"
)

var secretKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

var (
	errNoSecret       = errors.New("admin: no such secret")
	errSecretVersion  = errors.New("admin: the secret version is not readable")
	errSecretRequest  = errors.New("admin: secret request")
	errGrantNotPerson = errors.New("only an agent or a service can be granted a secret")
)

// secretRecord is a secret without its values.
type secretRecord struct {
	AccountID   string              `json:"account_id"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Version     int                 `json:"version"`
	Versions    []secretVersionMeta `json:"versions"`
	CreatedAt   time.Time           `json:"created_at"`
	UpdatedAt   time.Time           `json:"updated_at"`
	UpdatedBy   string              `json:"updated_by"`
}

type secretVersionMeta struct {
	Version      int       `json:"version"`
	Keys         []string  `json:"keys"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedBy    string    `json:"created_by"`
	SupersededAt time.Time `json:"superseded_at,omitzero"`
}

// secretVersionRecord holds one version's values, sealed as one JSON
// document.
type secretVersionRecord struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Sealed  string `json:"sealed"`
}

type secretGrant struct {
	Secret    string    `json:"secret"`
	Identity  string    `json:"identity"`
	ManagedBy string    `json:"managed_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

// SecretView is a secret as the management routes show it: never a value.
type SecretView struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Keys        []string            `json:"keys"`
	Version     int                 `json:"version"`
	Versions    []SecretVersionView `json:"versions"`
	Grants      []SecretGrantView   `json:"grants"`
	UpdatedAt   time.Time           `json:"updated_at"`
	UpdatedBy   string              `json:"updated_by"`
}

// SecretVersionView is one version; ReadableUntil is set on an earlier
// version while its overlap lasts.
type SecretVersionView struct {
	Version       int        `json:"version"`
	CreatedAt     time.Time  `json:"created_at"`
	CreatedBy     string     `json:"created_by"`
	ReadableUntil *time.Time `json:"readable_until,omitempty"`
}

// SecretGrantView is one identity a secret is granted to.
type SecretGrantView struct {
	Identity  string `json:"identity"`
	Name      string `json:"name"`
	ManagedBy string `json:"managed_by,omitempty"`
}

// SecretValue is what a granted identity reads.
type SecretValue struct {
	Name      string            `json:"name"`
	Version   int               `json:"version"`
	Values    map[string]string `json:"values"`
	CreatedAt time.Time         `json:"created_at"`
}

// GrantedSecret is one entry of GET /api/v1/agents/me/secrets.
type GrantedSecret struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// AuditRecord is one value read, write, grant, revoke or delete. Never a
// value. Transport is "nats" or "https", "local" for ImportSecret.
type AuditRecord struct {
	At           time.Time `json:"at"`
	Identity     string    `json:"identity"`
	IdentityName string    `json:"identity_name"`
	Action       string    `json:"action"`
	Secret       string    `json:"secret"`
	Version      int       `json:"version,omitempty"`
	Transport    string    `json:"transport"`
	Outcome      string    `json:"outcome"`
}

// RotationNotice is the payload of secrets.rotated.{name}.
type RotationNotice struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// SetSecretOverlap sets the overlap; zero or less restores the default.
func (adminServer *AdminServer) SetSecretOverlap(d time.Duration) {
	if d <= 0 {
		d = 0
	}
	adminServer.secretOverlap.Store(int64(d))
}

func (adminServer *AdminServer) overlap() time.Duration {
	if d := time.Duration(adminServer.secretOverlap.Load()); d > 0 {
		return d
	}
	return DefaultSecretOverlap
}

// ImportSecret writes a new version of a secret when values differ from
// its current version's, recorded as written by "import:"+source. It
// creates the secret when there is none; a non-empty description replaces
// the stored one.
func (adminServer *AdminServer) ImportSecret(accountID, name, description string, values map[string]string, source string) (version int, changed bool, err error) {
	if a, err := adminServer.st.GetAccountByID(accountID); err != nil || a.ID == "" {
		return 0, false, fmt.Errorf("import secret %s: no such account", name)
	}
	if err := validSecretInput(name, &description, values); err != nil {
		return 0, false, err
	}
	by := "import:" + source
	adminServer.vaultMu.Lock()
	rec, err := adminServer.getSecret(accountID, name)
	if err == nil && rec.Version > 0 {
		current, err := adminServer.openVersion(accountID, name, rec.Version)
		if err == nil && maps.Equal(current, values) {
			if description != "" && description != rec.Description {
				rec.Description = description
				err = adminServer.st.PutScoped(accountID, secretPrefix, name, rec)
			}
			adminServer.vaultMu.Unlock()
			return rec.Version, false, err
		}
	}
	var desc *string
	if description != "" {
		desc = &description
	}
	rec, created, err := adminServer.writeSecretLocked(accountID, name, desc, values, by)
	adminServer.vaultMu.Unlock()
	if err != nil {
		return 0, false, err
	}
	adminServer.afterWrite(accountID, rec, created, true)
	adminServer.audit(accountID, AuditRecord{Identity: by, IdentityName: by, Action: SecretActionWrite, Secret: name, Version: rec.Version, Transport: "local", Outcome: SecretOutcomeOK})
	return rec.Version, true, nil
}

// validSecretInput checks a name, a description and (when not nil)
// values. The errors name keys and limits, never values.
func validSecretInput(name string, description *string, values map[string]string) error {
	if !ValidName(name) {
		return fmt.Errorf("%w: the name is a DNS label", errSecretRequest)
	}
	if description != nil && len(*description) > maxSecretDescription {
		return fmt.Errorf("%w: the description is at most %d bytes", errSecretRequest, maxSecretDescription)
	}
	if values == nil {
		return nil
	}
	if len(values) < 1 || len(values) > maxSecretValues {
		return fmt.Errorf("%w: a version has 1 to %d values", errSecretRequest, maxSecretValues)
	}
	for k, v := range values {
		if !secretKeyPattern.MatchString(k) {
			return fmt.Errorf("%w: a key is [a-z0-9][a-z0-9_.-]{0,62}", errSecretRequest)
		}
		if len(v) > maxSecretValueBytes {
			return fmt.Errorf("%w: the value of %s is larger than 64 KiB", errSecretRequest, k)
		}
	}
	return nil
}

func (adminServer *AdminServer) getSecret(accountID, name string) (*secretRecord, error) {
	var rec secretRecord
	err := adminServer.st.GetScoped(accountID, secretPrefix, name, &rec)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return nil, errNoSecret
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func versionKey(name string, version int) string {
	return fmt.Sprintf("%s:%08d", name, version)
}

// openVersion returns a version's values.
func (adminServer *AdminServer) openVersion(accountID, name string, version int) (map[string]string, error) {
	// The sealed document opens only under the key it is read at; one that
	// does not (moved, in clear, another key) is logged by the store.
	var vr secretVersionRecord
	err := adminServer.st.getSealed(store.ScopedKey(accountID, secretVersionPrefix, versionKey(name, version)), &vr)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return nil, errSecretVersion
	}
	if err != nil {
		return nil, fmt.Errorf("secret %s version %d: %w", name, version, err)
	}
	values := map[string]string{}
	if err := json.Unmarshal([]byte(vr.Sealed), &values); err != nil {
		return nil, fmt.Errorf("secret %s version %d: the sealed values do not parse", name, version)
	}
	return values, nil
}

// writeSecretLocked writes a secret's description and, with values, a new
// version; it prunes the versions whose overlap ended. The caller holds
// vaultMu. created is true for a secret that did not exist.
func (adminServer *AdminServer) writeSecretLocked(accountID, name string, description *string, values map[string]string, by string) (*secretRecord, bool, error) {
	now := time.Now().UTC()
	rec, err := adminServer.getSecret(accountID, name)
	created := false
	if errors.Is(err, errNoSecret) {
		rec = &secretRecord{AccountID: accountID, Name: name, CreatedAt: now, Versions: []secretVersionMeta{}}
		created = true
	} else if err != nil {
		return nil, false, err
	}
	if description != nil {
		rec.Description = *description
	}
	rec.UpdatedAt, rec.UpdatedBy = now, by
	var put *secretVersionRecord
	var pruned []int
	if values != nil {
		plain, err := json.Marshal(values)
		if err != nil {
			return nil, false, err
		}
		keep := rec.Versions[:0]
		for _, v := range rec.Versions {
			switch {
			case v.Version == rec.Version:
				v.SupersededAt = now
				keep = append(keep, v)
			case !v.SupersededAt.IsZero() && now.After(v.SupersededAt.Add(adminServer.overlap())):
				pruned = append(pruned, v.Version)
			default:
				keep = append(keep, v)
			}
		}
		rec.Versions = keep
		rec.Version++
		keys := slices.Sorted(maps.Keys(values))
		rec.Versions = append(rec.Versions, secretVersionMeta{Version: rec.Version, Keys: keys, CreatedAt: now, CreatedBy: by})
		// Sealed holds the values in clear until sealedJSON seals them
		// under the version's own key.
		put = &secretVersionRecord{Name: name, Version: rec.Version, Sealed: string(plain)}
	}
	err = adminServer.st.Update(func(tx *store.Tx) error {
		if put != nil {
			key := store.ScopedKey(accountID, secretVersionPrefix, versionKey(name, put.Version))
			sealed, err := adminServer.st.sealedJSON(key, put)
			if err != nil {
				return err
			}
			if err := tx.Put(key, sealed); err != nil {
				return err
			}
		}
		for _, v := range pruned {
			if err := tx.Delete(store.ScopedKey(accountID, secretVersionPrefix, versionKey(name, v))); err != nil {
				return err
			}
		}
		return tx.PutJSON(store.ScopedKey(accountID, secretPrefix, name), rec)
	})
	if err != nil {
		return nil, false, err
	}
	return rec, created, nil
}

// afterWrite gives a new secret the managed grants that name it and,
// when a version was written, publishes the rotation notice.
func (adminServer *AdminServer) afterWrite(accountID string, rec *secretRecord, created, rotated bool) {
	if created {
		if err := adminServer.grantManagedFor(accountID, rec.Name); err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("secret", rec.Name).Msg("secrets: managed grants failed")
		}
	}
	if rotated {
		adminServer.publishRotation(accountID, rec.Name, rec.Version)
	}
}

// publishRotation publishes secrets.rotated.{name} in the secret's account
// on the account's collector connection. Without one the notice is
// skipped; agents over HTTPS poll and agents over NATS fetch again at
// their next connection.
func (adminServer *AdminServer) publishRotation(accountID, name string, version int) {
	var nc interface {
		Publish(string, []byte) error
	}
	if col := adminServer.collectors; col != nil {
		if c := col.Conn(accountID); c != nil {
			nc = c
		}
	}
	if nc == nil {
		adminServer.Logger.InfoE().Str("accountID", accountID).Str("secret", name).Int("version", version).Msg("secrets: no connection in the account; rotation notice skipped")
		return
	}
	data, _ := json.Marshal(RotationNotice{Name: name, Version: version})
	if err := nc.Publish(SubjectSecretRotated+name, data); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("secret", name).Msg("secrets: rotation notice failed")
	}
}

// readable reports whether a version of the secret can be read now.
func (adminServer *AdminServer) readable(rec *secretRecord, version int) (secretVersionMeta, bool) {
	for _, v := range rec.Versions {
		if v.Version != version {
			continue
		}
		if version == rec.Version {
			return v, true
		}
		return v, !v.SupersededAt.IsZero() && time.Now().Before(v.SupersededAt.Add(adminServer.overlap()))
	}
	return secretVersionMeta{}, false
}

func (adminServer *AdminServer) secretGrants(accountID string) ([]secretGrant, error) {
	var gs []secretGrant
	if err := adminServer.st.ListScoped(accountID, secretGrantPrefix, &gs); err != nil {
		return nil, err
	}
	return gs, nil
}

func grantKey(secret, identity string) string { return secret + ":" + identity }

func (adminServer *AdminServer) getGrant(accountID, secret, identity string) (*secretGrant, bool) {
	var g secretGrant
	if err := adminServer.st.GetScoped(accountID, secretGrantPrefix, grantKey(secret, identity), &g); err != nil {
		return nil, false
	}
	return &g, true
}

// grantedSecretNames lists the existing secrets an identity is granted.
func (adminServer *AdminServer) grantedSecretNames(accountID, identity string) []string {
	var out []string
	for _, s := range adminServer.grantedSecrets(accountID, identity) {
		out = append(out, s.Name)
	}
	return out
}

// grantedSecrets lists the secrets an identity is granted and their
// current versions, leaving out the ones missing or without a version.
func (adminServer *AdminServer) grantedSecrets(accountID, identity string) []GrantedSecret {
	gs, err := adminServer.secretGrants(accountID)
	if err != nil {
		return nil
	}
	out := []GrantedSecret{}
	for _, g := range gs {
		if g.Identity != identity {
			continue
		}
		if rec, err := adminServer.getSecret(accountID, g.Secret); err == nil && rec.Version > 0 {
			out = append(out, GrantedSecret{Name: g.Secret, Version: rec.Version})
		}
	}
	slices.SortFunc(out, func(a, b GrantedSecret) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}

// syncManagedGrants makes a managed agent's grants those it lists.
func (adminServer *AdminServer) syncManagedGrants(accountID string, agent *user.Agent) error {
	adminServer.vaultMu.Lock()
	defer adminServer.vaultMu.Unlock()
	gs, err := adminServer.secretGrants(accountID)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, s := range agent.ManagedSecrets {
		want[s] = true
	}
	have := map[string]bool{}
	for _, g := range gs {
		if g.Identity != agent.PublicKey {
			continue
		}
		if !want[g.Secret] {
			if err := adminServer.st.DeleteScoped(accountID, secretGrantPrefix, grantKey(g.Secret, g.Identity)); err != nil {
				return err
			}
			continue
		}
		have[g.Secret] = true
		if g.ManagedBy != agent.ManagedBy {
			g.ManagedBy = agent.ManagedBy
			if err := adminServer.st.PutScoped(accountID, secretGrantPrefix, grantKey(g.Secret, g.Identity), g); err != nil {
				return err
			}
		}
	}
	now := time.Now().UTC()
	for _, s := range agent.ManagedSecrets {
		if have[s] {
			continue
		}
		g := secretGrant{Secret: s, Identity: agent.PublicKey, ManagedBy: agent.ManagedBy, CreatedAt: now, CreatedBy: agent.ManagedBy}
		if err := adminServer.st.PutScoped(accountID, secretGrantPrefix, grantKey(s, agent.PublicKey), g); err != nil {
			return err
		}
	}
	return nil
}

// grantManagedFor writes the grants of the managed agents that list a
// secret created after them (or created again).
func (adminServer *AdminServer) grantManagedFor(accountID, secret string) error {
	adminServer.vaultMu.Lock()
	defer adminServer.vaultMu.Unlock()
	agents, err := adminServer.st.GetAgents(accountID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, a := range *agents {
		if a.ManagedBy == "" || !slices.Contains(a.ManagedSecrets, secret) {
			continue
		}
		g := secretGrant{Secret: secret, Identity: a.PublicKey, ManagedBy: a.ManagedBy, CreatedAt: now, CreatedBy: a.ManagedBy}
		if err := adminServer.st.PutScoped(accountID, secretGrantPrefix, grantKey(secret, a.PublicKey), g); err != nil {
			return err
		}
	}
	return nil
}

// deleteGrantsOf deletes every grant of an identity.
func (adminServer *AdminServer) deleteGrantsOf(accountID, identity string) error {
	adminServer.vaultMu.Lock()
	defer adminServer.vaultMu.Unlock()
	gs, err := adminServer.secretGrants(accountID)
	if err != nil {
		return err
	}
	for _, g := range gs {
		if g.Identity == identity {
			if err := adminServer.st.DeleteScoped(accountID, secretGrantPrefix, grantKey(g.Secret, g.Identity)); err != nil {
				return err
			}
		}
	}
	return nil
}

// audit stores one record, kept SecretAuditRetention. Records sort newest
// first under {secret}:.
func (adminServer *AdminServer) audit(accountID string, a AuditRecord) {
	if a.At.IsZero() {
		a.At = time.Now().UTC()
	}
	key := fmt.Sprintf("%s:%019d:%s", a.Secret, math.MaxInt64-a.At.UnixNano(), randomHex(4))
	if err := adminServer.st.PutScopedWithTTL(accountID, secretAuditPrefix, key, a, SecretAuditRetention); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("secret", a.Secret).Msg("secrets: audit write failed")
	}
	adminServer.Logger.InfoE().Str("accountID", accountID).Str("secret", a.Secret).Int("version", a.Version).
		Str("identity", a.Identity).Str("action", a.Action).Str("transport", a.Transport).Str("outcome", a.Outcome).Msg("secret access")
}

func (adminServer *AdminServer) auditRecords(accountID, secret string, limit int) ([]AuditRecord, error) {
	out := []AuditRecord{}
	err := adminServer.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: store.ScopedPrefix(accountID, secretAuditPrefix) + secret + ":", Limit: limit}, func(_ string, value []byte) error {
			var a AuditRecord
			if err := json.Unmarshal(value, &a); err == nil {
				out = append(out, a)
			}
			return nil
		})
	})
	return out, err
}

// secretView builds the management view of a secret.
func (adminServer *AdminServer) secretView(accountID string, rec *secretRecord, grants []secretGrant) SecretView {
	v := SecretView{
		Name: rec.Name, Description: rec.Description, Version: rec.Version, Keys: []string{},
		Versions: []SecretVersionView{}, Grants: []SecretGrantView{}, UpdatedAt: rec.UpdatedAt, UpdatedBy: rec.UpdatedBy,
	}
	now := time.Now()
	for i := len(rec.Versions) - 1; i >= 0; i-- {
		m := rec.Versions[i]
		vv := SecretVersionView{Version: m.Version, CreatedAt: m.CreatedAt, CreatedBy: m.CreatedBy}
		if m.Version == rec.Version {
			v.Keys = append(v.Keys, m.Keys...)
		} else {
			until := m.SupersededAt.Add(adminServer.overlap())
			if m.SupersededAt.IsZero() || !now.Before(until) {
				continue
			}
			vv.ReadableUntil = &until
		}
		v.Versions = append(v.Versions, vv)
	}
	var keys []string
	for _, g := range grants {
		if g.Secret == rec.Name {
			keys = append(keys, g.Identity)
		}
	}
	names, _ := adminServer.st.IdentitiesByPublicKey(accountID, keys)
	for _, g := range grants {
		if g.Secret == rec.Name {
			v.Grants = append(v.Grants, SecretGrantView{Identity: g.Identity, Name: names[g.Identity].Name, ManagedBy: g.ManagedBy})
		}
	}
	slices.SortFunc(v.Grants, func(a, b SecretGrantView) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.Identity < b.Identity {
			return -1
		}
		return 1
	})
	return v
}

// ---- Routes ---------------------------------------------------------------

// secretManager resolves the account a management route acts on and
// answers 403 or 404 itself; a refused write, grant, revoke or delete is
// audited as denied in the caller's account.
func (adminServer *AdminServer) secretManager(w http.ResponseWriter, r *http.Request, action string) (idCaller, string, bool) {
	c := adminServer.callerOf(r)
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok && action != "" && c.onRecord() && c.Account != "" {
		adminServer.audit(c.Account, AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: action, Secret: mux.Vars(r)["name"], Transport: requestTransport(r), Outcome: SecretOutcomeDenied})
	}
	return c, account, ok
}

// GetSecrets serves GET /api/v1/secrets.
func (adminServer *AdminServer) GetSecrets(w http.ResponseWriter, r *http.Request) {
	_, account, ok := adminServer.secretManager(w, r, "")
	if !ok {
		return
	}
	var recs []secretRecord
	if err := adminServer.st.ListScoped(account, secretPrefix, &recs); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the secrets could not be read")
		return
	}
	grants, err := adminServer.secretGrants(account)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the secrets could not be read")
		return
	}
	out := make([]SecretView, 0, len(recs))
	for i := range recs {
		out = append(out, adminServer.secretView(account, &recs[i], grants))
	}
	writeList(w, r, out, func(a, b SecretView) bool { return a.Name < b.Name })
}

// GetSecret serves GET /api/v1/secrets/{name}.
func (adminServer *AdminServer) GetSecret(w http.ResponseWriter, r *http.Request) {
	_, account, ok := adminServer.secretManager(w, r, "")
	if !ok {
		return
	}
	adminServer.writeSecretView(w, account, mux.Vars(r)["name"], http.StatusOK)
}

func (adminServer *AdminServer) writeSecretView(w http.ResponseWriter, account, name string, status int) {
	rec, err := adminServer.getSecret(account, name)
	if err != nil {
		writeErrorJSON(w, http.StatusNotFound, errSecretNotFound)
		return
	}
	grants, err := adminServer.secretGrants(account)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be read")
		return
	}
	writeJSONBody(w, status, adminServer.secretView(account, rec, grants))
}

// PutSecret serves PUT /api/v1/secrets/{name}: the description and, with
// values, a new version.
func (adminServer *AdminServer) PutSecret(w http.ResponseWriter, r *http.Request) {
	c, account, ok := adminServer.secretManager(w, r, SecretActionWrite)
	if !ok {
		return
	}
	name := mux.Vars(r)["name"]
	var in struct {
		Description *string           `json:"description"`
		Values      map[string]string `json:"values"`
	}
	if !decodeJSONBody(w, r, secretBodyLimit, &in) {
		return
	}
	if in.Values != nil && len(in.Values) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "values has 1 to 16 entries")
		return
	}
	if err := validSecretInput(name, in.Description, in.Values); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	adminServer.vaultMu.Lock()
	rec, created, err := adminServer.writeSecretLocked(account, name, in.Description, in.Values, c.ID)
	adminServer.vaultMu.Unlock()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("secret", name).Msg("secrets: write failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be written")
		return
	}
	adminServer.afterWrite(account, rec, created, in.Values != nil)
	if in.Values != nil {
		adminServer.audit(account, AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: SecretActionWrite, Secret: name, Version: rec.Version, Transport: requestTransport(r), Outcome: SecretOutcomeOK})
	}
	adminServer.writeSecretView(w, account, name, http.StatusOK)
}

// DeleteSecret serves DELETE /api/v1/secrets/{name}: its versions and
// grants go, its audit stays until it ages out.
func (adminServer *AdminServer) DeleteSecret(w http.ResponseWriter, r *http.Request) {
	c, account, ok := adminServer.secretManager(w, r, SecretActionDelete)
	if !ok {
		return
	}
	name := mux.Vars(r)["name"]
	adminServer.vaultMu.Lock()
	rec, err := adminServer.getSecret(account, name)
	deleted := false
	if err == nil {
		grants, gerr := adminServer.secretGrants(account)
		err = gerr
		if err == nil {
			err = adminServer.st.Update(func(tx *store.Tx) error {
				for _, v := range rec.Versions {
					if err := tx.Delete(store.ScopedKey(account, secretVersionPrefix, versionKey(name, v.Version))); err != nil {
						return err
					}
				}
				for _, g := range grants {
					if g.Secret == name {
						if err := tx.Delete(store.ScopedKey(account, secretGrantPrefix, grantKey(g.Secret, g.Identity))); err != nil {
							return err
						}
					}
				}
				return tx.Delete(store.ScopedKey(account, secretPrefix, name))
			})
		}
		deleted = err == nil
	} else if errors.Is(err, errNoSecret) {
		err = nil
	}
	adminServer.vaultMu.Unlock()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("secret", name).Msg("secrets: delete failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be deleted")
		return
	}
	outcome := SecretOutcomeOK
	if !deleted {
		outcome = SecretOutcomeNotFound
	}
	adminServer.audit(account, AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: SecretActionDelete, Secret: name, Transport: requestTransport(r), Outcome: outcome})
	writeJSONBody(w, http.StatusOK, map[string]any{"name": name, "deleted": deleted})
}

// grantTarget checks the identity of a grant route: an agent or a service
// of the account, neither managed nor with a managed grant on the secret.
// It answers itself and reports whether to go on.
func (adminServer *AdminServer) grantTarget(w http.ResponseWriter, account, name, identity string) bool {
	if _, err := adminServer.getSecret(account, name); err != nil {
		writeErrorJSON(w, http.StatusNotFound, errSecretNotFound)
		return false
	}
	if g, ok := adminServer.getGrant(account, name, identity); ok && g.ManagedBy != "" {
		writeErrorJSON(w, http.StatusConflict, "managed by "+g.ManagedBy)
		return false
	}
	if a, err := adminServer.st.GetAgentByPublicKey(account, identity); err == nil {
		return !refuseManagedAgent(w, a)
	}
	return true
}

// PutSecretGrant serves PUT /api/v1/secrets/{name}/grants/{identity}. The
// body, if any, is ignored.
func (adminServer *AdminServer) PutSecretGrant(w http.ResponseWriter, r *http.Request) {
	c, account, ok := adminServer.secretManager(w, r, SecretActionGrant)
	if !ok {
		return
	}
	name, identity := mux.Vars(r)["name"], mux.Vars(r)["identity"]
	adminServer.vaultMu.Lock()
	defer adminServer.vaultMu.Unlock()
	if !adminServer.grantTarget(w, account, name, identity) {
		return
	}
	ids, err := adminServer.st.IdentitiesByPublicKey(account, []string{identity})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the identity could not be read")
		return
	}
	switch ids[identity].Kind {
	case IdentityKindAgent, IdentityKindService:
	case IdentityKindUser:
		writeErrorJSON(w, http.StatusBadRequest, errGrantNotPerson.Error())
		return
	default:
		writeErrorJSON(w, http.StatusNotFound, "no identity of the account has this public key")
		return
	}
	if _, exists := adminServer.getGrant(account, name, identity); !exists {
		g := secretGrant{Secret: name, Identity: identity, CreatedAt: time.Now().UTC(), CreatedBy: c.ID}
		if err := adminServer.st.PutScoped(account, secretGrantPrefix, grantKey(name, identity), g); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, "the grant could not be stored")
			return
		}
	}
	adminServer.audit(account, AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: SecretActionGrant, Secret: name, Transport: requestTransport(r), Outcome: SecretOutcomeOK})
	adminServer.writeSecretView(w, account, name, http.StatusOK)
}

// DeleteSecretGrant serves DELETE /api/v1/secrets/{name}/grants/{identity}.
func (adminServer *AdminServer) DeleteSecretGrant(w http.ResponseWriter, r *http.Request) {
	c, account, ok := adminServer.secretManager(w, r, SecretActionRevoke)
	if !ok {
		return
	}
	name, identity := mux.Vars(r)["name"], mux.Vars(r)["identity"]
	adminServer.vaultMu.Lock()
	defer adminServer.vaultMu.Unlock()
	if !adminServer.grantTarget(w, account, name, identity) {
		return
	}
	outcome := SecretOutcomeNotFound
	if _, exists := adminServer.getGrant(account, name, identity); exists {
		if err := adminServer.st.DeleteScoped(account, secretGrantPrefix, grantKey(name, identity)); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, "the grant could not be deleted")
			return
		}
		outcome = SecretOutcomeOK
	}
	adminServer.audit(account, AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: SecretActionRevoke, Secret: name, Transport: requestTransport(r), Outcome: outcome})
	adminServer.writeSecretView(w, account, name, http.StatusOK)
}

// GetSecretAudit serves GET /api/v1/secrets/{name}/audit?limit=100.
func (adminServer *AdminServer) GetSecretAudit(w http.ResponseWriter, r *http.Request) {
	_, account, ok := adminServer.secretManager(w, r, "")
	if !ok {
		return
	}
	limit := defaultAuditLimit
	if q := r.URL.Query().Get("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > maxAuditLimit {
			writeErrorJSON(w, http.StatusBadRequest, "limit is between 1 and 1000")
			return
		}
		limit = n
	}
	recs, err := adminServer.auditRecords(account, mux.Vars(r)["name"], limit)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the audit could not be read")
		return
	}
	writeJSONBody(w, http.StatusOK, recs)
}

// GetSecretValue serves GET /api/v1/secrets/{name}/value?version=N to a
// granted identity of the secret's account. No grant and no secret are the
// same 404.
func (adminServer *AdminServer) GetSecretValue(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	name := mux.Vars(r)["name"]
	account := c.Account
	rec := AuditRecord{Identity: c.ID, IdentityName: c.Name, Action: SecretActionRead, Secret: name, Transport: requestTransport(r)}
	notFound := func(outcome string) {
		rec.Outcome = outcome
		adminServer.audit(account, rec)
		writeErrorJSON(w, http.StatusNotFound, errSecretNotFound)
	}
	if !c.onRecord() {
		writeErrorJSON(w, http.StatusUnauthorized, "the identity is not on record")
		return
	}
	if !ValidName(name) {
		writeErrorJSON(w, http.StatusNotFound, errSecretNotFound)
		return
	}
	if c.agent != nil {
		adminServer.st.touchAgent(account, c.PublicKey)
	}
	secret, err := adminServer.getSecret(account, name)
	if err != nil {
		notFound(SecretOutcomeNotFound)
		return
	}
	if _, granted := adminServer.getGrant(account, name, c.PublicKey); !granted {
		notFound(SecretOutcomeDenied)
		return
	}
	version := secret.Version
	if q := r.URL.Query().Get("version"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 {
			writeErrorJSON(w, http.StatusBadRequest, "version is a positive integer")
			return
		}
		version = n
	}
	rec.Version = version
	meta, ok := adminServer.readable(secret, version)
	if !ok || version == 0 {
		notFound(SecretOutcomeNotFound)
		return
	}
	values, err := adminServer.openVersion(account, name, version)
	if errors.Is(err, errSecretVersion) {
		notFound(SecretOutcomeNotFound)
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("secret", name).Msg("secrets: open failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be read")
		return
	}
	rec.Outcome = SecretOutcomeOK
	adminServer.audit(account, rec)
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, http.StatusOK, SecretValue{Name: name, Version: version, Values: values, CreatedAt: meta.CreatedAt})
}

// GetMySecrets serves GET /api/v1/agents/me/secrets: the secrets the
// caller is granted and their current versions. Not audited.
func (adminServer *AdminServer) GetMySecrets(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if !c.onRecord() {
		writeErrorJSON(w, http.StatusUnauthorized, "the identity is not on record")
		return
	}
	if c.agent != nil {
		adminServer.st.touchAgent(c.Account, c.PublicKey)
	}
	writeJSONBody(w, http.StatusOK, adminServer.grantedSecrets(c.Account, c.PublicKey))
}
