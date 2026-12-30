package admin

import (
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
)

// ServiceJWTLifetime is how long a JWT ServiceCredentials mints lasts. A
// ServiceSession mints the next one at half of it. It is a variable for
// SetLifetimesForTest alone; a product never changes it.
var ServiceJWTLifetime = 24 * time.Hour

// SetLifetimesForTest sets ServiceJWTLifetime and HostJWTLifetime, for
// tests only: a product's test that runs a renewal (a ServiceSession, a
// host agent) shortens them to seconds. A JWT's times are whole seconds,
// so a lifetime under two seconds renews at once. Call it before the admin
// server and anything that mints starts, and call the function it returns
// once they have closed (t.Cleanup); the variables are not guarded, so a
// change while something mints is a data race.
func SetLifetimesForTest(service, host time.Duration) (restore func()) {
	oldService, oldHost := ServiceJWTLifetime, HostJWTLifetime
	ServiceJWTLifetime, HostJWTLifetime = service, host
	return func() {
		ServiceJWTLifetime, HostJWTLifetime = oldService, oldHost
	}
}

// serviceRenewRetry is how soon a ServiceSession tries again after a
// renewal failed.
const serviceRenewRetry = time.Minute

// ServiceSession keeps one service identity's credentials current: at half
// their lifetime it mints again (a failure retried every minute), calls
// SetJWT and Reconnect on every attached client, and from then on answers
// the new JWT. A renewal logs one line naming the account, the service and
// the outcome, never the JWT or the seed.
type ServiceSession struct {
	account, service string
	mint             func() (*user.Credentials, error)
	log              func(outcome string, err error)
	retry            time.Duration

	mu      sync.Mutex
	creds   user.Credentials
	clients []*messenger.Client
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
}

// NewServiceSession mints the service's credentials (ServiceCredentials:
// the account and the service are made on first use) and keeps them
// current until Close.
func (adminServer *AdminServer) NewServiceSession(accountName, serviceName string) (*ServiceSession, error) {
	return adminServer.newServiceSession(accountName, serviceName, func() (*user.Credentials, error) {
		return adminServer.ServiceCredentials(accountName, serviceName)
	})
}

// NewServiceSessionByID is NewServiceSession for an account known by its
// ID: the service is made on first use, the account never is. It fails
// when no account has the ID, and so does every renewal once the account
// is deleted, so a session that outlives its account cannot bring it back.
// The credentials carry no trusted accounts.
func (adminServer *AdminServer) NewServiceSessionByID(accountID, serviceName string) (*ServiceSession, error) {
	account, err := adminServer.st.GetAccountByID(accountID)
	if err != nil || account.ID == "" || account.ID != accountID {
		return nil, errNoSuchAccount
	}
	return adminServer.newAccountServiceSession(accountID, account.Name, serviceName)
}

// errNoSuchAccount is the failure of a by-ID session whose account is not
// on record.
var errNoSuchAccount = errors.New("admin: service session: no such account")

// newAccountServiceSession is NewServiceSessionByID with the account's
// name in hand (the collectors' per-account identities, the assistant's).
// accountName names it in the log lines.
func (adminServer *AdminServer) newAccountServiceSession(accountID, accountName, serviceName string) (*ServiceSession, error) {
	return adminServer.newServiceSession(accountName, serviceName, func() (*user.Credentials, error) {
		// Serialized with ServiceCredentials, so two first calls cannot
		// make two identities of the same name.
		adminServer.serviceCredentialsMu.Lock()
		defer adminServer.serviceCredentialsMu.Unlock()
		// The account is never made here: a deleted one stays deleted,
		// and no service record is written for it.
		if account, err := adminServer.st.GetAccountByID(accountID); err != nil || account.ID != accountID {
			return nil, errNoSuchAccount
		}
		return adminServer.serviceCredentialsForAccount(accountID, serviceName)
	})
}

// newServiceSession is a session whose credentials mint makes; accountName
// names the account in the log lines.
func (adminServer *AdminServer) newServiceSession(accountName, serviceName string, mint func() (*user.Credentials, error)) (*ServiceSession, error) {
	s := &ServiceSession{
		account: accountName,
		service: serviceName,
		mint:    mint,
		retry:   serviceRenewRetry,
	}
	s.log = func(outcome string, err error) {
		event := adminServer.Logger.InfoE()
		if err != nil {
			event = adminServer.Logger.WarnE().Err(err)
		}
		event.Str("account", accountName).Str("service", serviceName).Str("outcome", outcome).Msg("service session renewal")
	}
	if err := s.start(); err != nil {
		return nil, err
	}
	return s, nil
}

// start mints the first credentials and runs the renewal loop.
func (s *ServiceSession) start() error {
	creds, err := s.mint()
	if err != nil {
		return err
	}
	if creds.JWT == "" || creds.Expires.IsZero() {
		return errors.New("admin: service session: the credentials have no expiring JWT")
	}
	s.creds = *creds
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	go s.loop()
	return nil
}

// Credentials returns the current credentials.
func (s *ServiceSession) Credentials() user.Credentials {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.creds
	c.TrustedAccounts = append([]string(nil), s.creds.TrustedAccounts...)
	return c
}

// Token returns the current JWT, for a bearer. It fails once the JWT has
// expired, which happens only while renewals fail.
func (s *ServiceSession) Token() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !time.Now().Before(s.creds.Expires) {
		return "", errors.New("admin: service session: the credentials have expired")
	}
	return s.creds.JWT, nil
}

// Attach has every renewal move the client onto the new JWT. A client
// that presents another JWT than the current one is moved at once.
func (s *ServiceSession) Attach(mc *messenger.Client) {
	if mc == nil {
		return
	}
	s.mu.Lock()
	s.clients = append(s.clients, mc)
	current := s.creds.JWT
	s.mu.Unlock()
	if mc.JWT() != current {
		mc.SetJWT(current)
		_ = mc.Reconnect()
	}
}

// setRetry changes how soon a failed renewal is tried again.
func (s *ServiceSession) setRetry(d time.Duration) {
	s.mu.Lock()
	s.retry = d
	s.mu.Unlock()
}

// Close stops the renewals. The clients are the caller's to close.
func (s *ServiceSession) Close() {
	s.once.Do(func() {
		close(s.stop)
		<-s.done
	})
}

// renewAt is when the credentials in hand are renewed: half way between
// their issue and their expiry.
func renewAt(c user.Credentials) time.Time {
	issued := c.Expires.Add(-ServiceJWTLifetime)
	if claims, err := jwt.DecodeUserClaims(c.JWT); err == nil && claims.IssuedAt > 0 {
		issued = time.Unix(claims.IssuedAt, 0)
	}
	return issued.Add(c.Expires.Sub(issued) / 2)
}

func (s *ServiceSession) loop() {
	defer close(s.done)
	s.mu.Lock()
	next := renewAt(s.creds)
	s.mu.Unlock()
	for {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-s.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		if err := s.renew(); err != nil {
			s.log("failed", err)
			s.mu.Lock()
			next = time.Now().Add(s.retry)
			s.mu.Unlock()
			continue
		}
		s.log("renewed", nil)
		s.mu.Lock()
		next = renewAt(s.creds)
		s.mu.Unlock()
	}
}

// renew mints new credentials and moves every attached client onto them.
func (s *ServiceSession) renew() error {
	creds, err := s.mint()
	if err != nil {
		return err
	}
	if creds.JWT == "" || creds.Expires.IsZero() {
		return errors.New("admin: service session: the credentials have no expiring JWT")
	}
	s.mu.Lock()
	s.creds = *creds
	clients := append([]*messenger.Client(nil), s.clients...)
	s.mu.Unlock()
	for _, mc := range clients {
		mc.SetJWT(creds.JWT)
		// A client that is not connected takes the JWT at its next
		// connect.
		_ = mc.Reconnect()
	}
	return nil
}

// mintServiceToken mints a JWT for the service, expiring after
// ServiceJWTLifetime, and says when it expires.
func (adminServer *AdminServer) mintServiceToken(accountID string, service *user.Service) (string, time.Time, error) {
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return "", time.Time{}, err
	}
	token, err := service.MintToken(kp, ServiceJWTLifetime)
	if err != nil {
		return "", time.Time{}, err
	}
	claims, err := jwt.DecodeUserClaims(token)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, time.Unix(claims.Expires, 0), nil
}

// ////////////////////////////////////////////////////////////////////////////
// Revocation
// ////////////////////////////////////////////////////////////////////////////

// longestJWTLifetime is the longest lifetime of a JWT the admin issues to
// an identity of the account: a revocation older than it stops nothing
// that has not expired.
func (adminServer *AdminServer) longestJWTLifetime(accountID string) time.Duration {
	longest := max(time.Duration(adminServer.tokenMinutes)*time.Minute, HostJWTLifetime, KubernetesJWTLifetime, ServiceJWTLifetime, MaxUserTokenTTL)
	if accountID != "" && accountID == adminServer.st.nodesAccountID() {
		longest = max(longest, NodeJWTLifetime)
	}
	return longest
}

// revokeIdentity writes the identity's public key into its account's
// revocations at at (the NATS server then refuses and closes every
// connection whose JWT was issued at or before it), drops the entries
// older than the longest JWT lifetime the account issues, signs the
// account again and pushes it, as revokeNodeKey does.
func (adminServer *AdminServer) revokeIdentity(accountID, publicKey string, at time.Time) error {
	if publicKey == "" {
		return nil
	}
	return adminServer.revokeKeys(accountID, []string{publicKey}, at)
}

// revokeKeys is revokeIdentity for several keys of one account, in one
// signing and one push.
func (adminServer *AdminServer) revokeKeys(accountID string, publicKeys []string, at time.Time) error {
	if accountID == "" || len(publicKeys) == 0 {
		return nil
	}
	adminServer.accountClaimsMu.Lock()
	defer adminServer.accountClaimsMu.Unlock()
	account, err := adminServer.st.GetAccountByID(accountID)
	if err != nil {
		return err
	}
	if account.ID == "" || account.Token == "" {
		return errors.New("admin: revoke: no such account")
	}
	claims, err := jwt.DecodeAccountClaims(account.Token)
	if err != nil {
		return err
	}
	for _, publicKey := range publicKeys {
		if publicKey != "" {
			claims.RevokeAt(publicKey, at)
		}
	}
	adminServer.pruneRevocations(accountID, claims, time.Now().Add(-adminServer.longestJWTLifetime(accountID)))
	if err := adminServer.signAccount(&account, claims); err != nil {
		return err
	}
	adminServer.pushAccountNow(accountID)
	return nil
}

// revokeDeletedAccount revokes every JWT the account signed (jwt.All, now)
// and pushes the account's JWT, before its record is deleted. When the push
// is queued, the JWT is kept in deletedClaims, which the queue pushes once
// the record is gone. A failure is logged: the account's bearers already
// fail on HTTP, which no longer trusts it.
func (adminServer *AdminServer) revokeDeletedAccount(accountID string) {
	if err := adminServer.revokeKeys(accountID, []string{jwt.All}, time.Now()); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("revoke: writing the deleted account's revocation failed")
		return
	}
	adminServer.claimUpdatesMu.Lock()
	defer adminServer.claimUpdatesMu.Unlock()
	if !slices.Contains(adminServer.claimUpdates, accountID) {
		return
	}
	account, err := adminServer.st.GetAccountByID(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("revoke: the deleted account's queued JWT could not be kept")
		return
	}
	if adminServer.deletedClaims == nil {
		adminServer.deletedClaims = map[string]string{}
	}
	adminServer.deletedClaims[accountID] = account.Token
}

// pruneRevocations drops the account's revocations made before cutoff: the
// JWTs they stop have expired. It keeps jwt.All, and the key of every
// identity that held a stored token before v0.39.0 (LegacyJWTKeys): a JWT
// handed out then may carry no expiry, so its revocation never ends. When
// the set cannot be read, nothing is dropped.
func (adminServer *AdminServer) pruneRevocations(accountID string, claims *jwt.AccountClaims, cutoff time.Time) {
	legacy, err := adminServer.st.LegacyJWTKeys(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("revoke: reading the legacy keys failed; no revocation dropped")
		return
	}
	for key, ts := range claims.Revocations {
		if key == jwt.All || ts >= cutoff.Unix() || legacy[key] {
			continue
		}
		delete(claims.Revocations, key)
	}
}

// identityDeleted revokes a deleted identity's JWTs on NATS and removes its
// API keys. A failure is logged: the record is gone, so its bearers, its
// keys included, already fail on HTTP.
func (adminServer *AdminServer) identityDeleted(accountID, kind, publicKey string) {
	if publicKey == "" {
		return
	}
	if _, err := adminServer.st.DeleteAPIKeysOf(accountID, publicKey); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("kind", kind).Msg("api keys: removing a deleted identity's keys failed")
	}
	if err := adminServer.revokeIdentity(accountID, publicKey, time.Now()); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("kind", kind).Str("publicKey", publicKey).Msg("revoke: writing the deleted identity into the account failed")
	}
}

// revokeUserSessions sets the user's TokensValidAfter to now, which ends
// every token issued before this second, and writes the matching NATS
// revocation (TokensValidAfter - 1, so a token minted in the same second
// stays valid there too). It returns the new value. The write is the
// store's UpdateUser, so no other user write in between puts the old
// value back, and now is taken under its lock: a token signed under it
// (signServiceBearer, signSession, signOwnCredentials) while the revocation
// waited is not dated after it. u takes the new value only where it had the
// stored one: a sign-in that goes on with u after it ended the sessions of an
// administrator it demoted is refused when somebody else ended them since it
// read u.
func (adminServer *AdminServer) revokeUserSessions(accountID string, u *user.User) (int64, error) {
	var now, before int64
	if _, err := adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		now = time.Now().Unix()
		before = cur.TokensValidAfter
		cur.TokensValidAfter = max(before, now)
		return nil
	}); err != nil {
		return 0, err
	}
	if u.TokensValidAfter == before {
		u.TokensValidAfter = max(before, now)
	}
	adminServer.stepUp.shut(accountID, u.ID)
	if err := adminServer.revokeIdentity(accountID, u.PublicKey, time.Unix(now-1, 0)); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("userID", u.ID).Msg("revoke sessions: writing the revocation into the account failed")
	}
	return now, nil
}

type revokeSessionsResponse struct {
	TokensValidAfter int64 `json:"tokens_valid_after"`
}

// RevokeMySessions ends every session of the calling user: POST
// /api/v1/users/me/revoke-sessions. Agents and services get 403.
func (adminServer *AdminServer) RevokeMySessions(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	u, err := adminServer.st.GetUserByID(c.Account, c.ID)
	if err != nil || u.ID == "" {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	at, err := adminServer.revokeUserSessions(c.Account, u)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("userID", u.ID).Msg("revoke sessions: failed")
		writeErrorJSON(w, http.StatusInternalServerError, "revoking the sessions failed")
		return
	}
	adminServer.Logger.InfoE().Str("caller", c.ID).Str("userID", u.ID).Str("outcome", "revoked").Msg("revoke sessions")
	writeJSONBody(w, http.StatusOK, revokeSessionsResponse{TokensValidAfter: at})
}

// RevokeUserSessions ends every session of a user of the account the
// caller administers (for a super administrator the one ?account_id=
// names): POST /api/v1/users/{userID}/revoke-sessions.
func (adminServer *AdminServer) RevokeUserSessions(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		return
	}
	userID := mux.Vars(r)["userID"]
	u, err := adminServer.st.GetUserByID(account, userID)
	if err != nil || u.ID == "" || u.ID != userID {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	at, err := adminServer.revokeUserSessions(account, u)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("userID", u.ID).Msg("revoke sessions: failed")
		writeErrorJSON(w, http.StatusInternalServerError, "revoking the sessions failed")
		return
	}
	adminServer.Logger.InfoE().Str("caller", c.ID).Str("userID", u.ID).Str("outcome", "revoked").Msg("revoke sessions")
	writeJSONBody(w, http.StatusOK, revokeSessionsResponse{TokensValidAfter: at})
}

// ////////////////////////////////////////////////////////////////////////////
// Stored tokens
// ////////////////////////////////////////////////////////////////////////////

// StoredTokenCounts are how many records of each kind had a stored token
// that ClearStoredTokens cleared.
type StoredTokenCounts struct {
	Users, Agents, Services int
}

// legacyJWTPrefix is the account-scoped record of LegacyJWTKeys.
const legacyJWTPrefix = "legacyjwtkeys"

type legacyJWTKeySet struct {
	Keys []string `json:"keys"`
	// ClearedAt is when ClearStoredTokens first cleared a stored token of
	// the account, in Unix seconds.
	ClearedAt int64 `json:"cleared_at,omitempty"`
	// Pending are the keys whose revocation is not written yet, with the
	// kind of their identity (user, agent or service).
	Pending map[string]string `json:"pending,omitempty"`
}

func (s *Store) legacyJWTKeySet(accountID string) (legacyJWTKeySet, error) {
	var set legacyJWTKeySet
	if err := s.GetScoped(accountID, legacyJWTPrefix, "set", &set); err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
		return set, err
	}
	return set, nil
}

// LegacyJWTKeys are the public keys of the account's identities that held
// a stored token when ClearStoredTokens cleared it: the JWTs handed out
// before v0.39.0 carry no expiry, so a revocation of such a key is never
// dropped. An account with none answers an empty set.
func (s *Store) LegacyJWTKeys(accountID string) (map[string]bool, error) {
	var set legacyJWTKeySet
	if err := s.GetScoped(accountID, legacyJWTPrefix, "set", &set); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	keys := make(map[string]bool, len(set.Keys))
	for _, k := range set.Keys {
		keys[k] = true
	}
	return keys, nil
}

// addLegacyJWTKeys adds keys (public key to kind) to the account's
// LegacyJWTKeys and to the keys whose revocation is pending, and sets
// ClearedAt when it is not set yet.
func (s *Store) addLegacyJWTKeys(accountID string, keys map[string]string, now time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	set, err := s.legacyJWTKeySet(accountID)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, k := range set.Keys {
		have[k] = true
	}
	if set.Pending == nil {
		set.Pending = map[string]string{}
	}
	for k, kind := range keys {
		if k == "" || have[k] {
			continue
		}
		have[k] = true
		set.Keys = append(set.Keys, k)
		set.Pending[k] = kind
	}
	slices.Sort(set.Keys)
	if set.ClearedAt == 0 {
		set.ClearedAt = now.Unix()
	}
	return s.PutScoped(accountID, legacyJWTPrefix, "set", &set)
}

// ClearStoredTokens clears the token earlier versions stored in every
// user, agent and service record of every account, and adds the public key
// of each record it clears to the account's LegacyJWTKeys first, with its
// revocation pending (AdminServer.revokeLegacyJWTs writes it). It is
// idempotent: a second run finds none.
func (s *Store) ClearStoredTokens() (StoredTokenCounts, error) {
	var n StoredTokenCounts
	accounts, err := s.GetAccounts()
	if err != nil {
		return n, err
	}
	now := time.Now()
	for _, account := range *accounts {
		if err := s.recordLegacyJWTKeys(account.ID, now); err != nil {
			return n, err
		}
		users, err := s.GetUsers(account.ID)
		if err != nil {
			return n, err
		}
		for i := range *users {
			u := &(*users)[i]
			if u.Token == "" {
				continue
			}
			u.Token = ""
			if err := s.PutUser(account.ID, u); err != nil {
				return n, err
			}
			n.Users++
		}
		agents, err := s.GetAgents(account.ID)
		if err != nil {
			return n, err
		}
		for i := range *agents {
			a := &(*agents)[i]
			if a.Token == "" {
				continue
			}
			a.Token = ""
			if err := s.PutAgent(account.ID, a); err != nil {
				return n, err
			}
			n.Agents++
		}
		services, err := s.GetServices(account.ID)
		if err != nil {
			return n, err
		}
		for i := range *services {
			sv := &(*services)[i]
			if sv.Token == "" {
				continue
			}
			sv.Token = ""
			if err := s.PutService(account.ID, sv); err != nil {
				return n, err
			}
			n.Services++
		}
	}
	return n, nil
}

// recordLegacyJWTKeys adds the public key of every user, agent and service
// of the account that still holds a stored token to its LegacyJWTKeys.
func (s *Store) recordLegacyJWTKeys(accountID string, now time.Time) error {
	keys := map[string]string{}
	users, err := s.GetUsers(accountID)
	if err != nil {
		return err
	}
	for _, u := range *users {
		if u.Token != "" {
			keys[u.PublicKey] = IdentityKindUser
		}
	}
	agents, err := s.GetAgents(accountID)
	if err != nil {
		return err
	}
	for _, a := range *agents {
		if a.Token != "" {
			keys[a.PublicKey] = IdentityKindAgent
		}
	}
	services, err := s.GetServices(accountID)
	if err != nil {
		return err
	}
	for _, sv := range *services {
		if sv.Token != "" {
			keys[sv.PublicKey] = IdentityKindService
		}
	}
	return s.addLegacyJWTKeys(accountID, keys, now)
}

// clearStoredTokens runs ClearStoredTokens at the start and logs one line
// with the counts.
func (adminServer *AdminServer) clearStoredTokens() {
	n, err := adminServer.st.ClearStoredTokens()
	event := adminServer.Logger.InfoE()
	if err != nil {
		event = adminServer.Logger.ErrorE().Err(err)
	}
	event.Int("users", n.Users).Int("agents", n.Agents).Int("services", n.Services).Msg("initialize: stored identity tokens cleared")
	adminServer.revokeLegacyJWTs()
}

// legacyAgentRevocationDelay is how long after the clearing an agent's
// legacy revocation waits: the JWTs a paired agent held then expire within
// it, and the agent has renewed, so the revocation ends only the stored
// tokens handed out before, which carry no expiry.
var legacyAgentRevocationDelay = max(HostJWTLifetime, KubernetesJWTLifetime) + time.Minute

// revokeLegacyJWTs writes the pending revocations of LegacyJWTKeys into
// each account's JWT at ClearedAt - 1, so that a JWT handed out before
// v0.39.0 (a stored token or a credentials file, with no expiry) no longer
// connects to NATS, while one minted from the clearing on does. A user's
// and a service's are due at once: their JWTs are minted afresh after the
// start. An agent's is due legacyAgentRevocationDelay after the clearing,
// so a paired agent is not cut off before it has renewed. A timer runs it
// again at the next due time; a failure leaves the key pending for the
// next start.
func (adminServer *AdminServer) revokeLegacyJWTs() {
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("revoke: legacy JWTs: reading the accounts failed")
		return
	}
	now := time.Now()
	var next time.Time
	for _, account := range *accounts {
		set, err := adminServer.st.legacyJWTKeySet(account.ID)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", account.ID).Msg("revoke: legacy JWTs: reading the set failed")
			continue
		}
		if len(set.Pending) == 0 {
			continue
		}
		cleared := time.Unix(set.ClearedAt, 0)
		var due []string
		counts := map[string]int{}
		for key, kind := range set.Pending {
			at := cleared
			if kind == IdentityKindAgent {
				at = cleared.Add(legacyAgentRevocationDelay)
			}
			if now.Before(at) {
				if next.IsZero() || at.Before(next) {
					next = at
				}
				continue
			}
			due = append(due, key)
			counts[kind]++
		}
		if len(due) == 0 {
			continue
		}
		slices.Sort(due)
		if err := adminServer.revokeKeys(account.ID, due, cleared.Add(-time.Second)); err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", account.ID).Int("keys", len(due)).Msg("revoke: legacy JWTs: writing the revocations failed; left pending")
			continue
		}
		if err := adminServer.st.dropPendingLegacyKeys(account.ID, due); err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", account.ID).Msg("revoke: legacy JWTs: updating the set failed")
		}
		adminServer.Logger.InfoE().Str("accountID", account.ID).Int("users", counts[IdentityKindUser]).
			Int("agents", counts[IdentityKindAgent]).Int("services", counts[IdentityKindService]).
			Msg("revoke: JWTs handed out before the stored tokens were cleared")
	}
	adminServer.legacyRevokeMu.Lock()
	defer adminServer.legacyRevokeMu.Unlock()
	if adminServer.legacyRevoke != nil {
		adminServer.legacyRevoke.Stop()
		adminServer.legacyRevoke = nil
	}
	if !next.IsZero() && !adminServer.legacyClosed {
		adminServer.legacyRevoke = time.AfterFunc(time.Until(next), adminServer.revokeLegacyJWTs)
	}
}

// stopLegacyRevocations stops the timer of revokeLegacyJWTs; the pending
// keys stay in the store for the next start.
func (adminServer *AdminServer) stopLegacyRevocations() {
	adminServer.legacyRevokeMu.Lock()
	defer adminServer.legacyRevokeMu.Unlock()
	adminServer.legacyClosed = true
	if adminServer.legacyRevoke != nil {
		adminServer.legacyRevoke.Stop()
		adminServer.legacyRevoke = nil
	}
}

// dropPendingLegacyKeys removes keys from the account's pending legacy
// revocations; they stay in LegacyJWTKeys.
func (s *Store) dropPendingLegacyKeys(accountID string, keys []string) error {
	set, err := s.legacyJWTKeySet(accountID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		delete(set.Pending, k)
	}
	return s.PutScoped(accountID, legacyJWTPrefix, "set", &set)
}
