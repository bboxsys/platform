package admin

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
	"github.com/nats-io/nkeys"
)

// Pairing tokens, pairing, sign-in and renewal
// (docs/AGENT_PAIRING_AND_SECRETS.md). A token is never logged, stored or
// listed: the store keeps the SHA-256 of its secret part.

const (
	// PairingTokenPrefix starts every pairing token.
	PairingTokenPrefix = "bbp1."

	pairingPrefix          = "pairing"
	defaultPairingTTL      = 60
	maxPairingTTL          = 1440
	agentRequestLimit      = 16 << 10
	renewProofWindow       = 5 * time.Minute
	signInTimeout          = 15 * time.Second
	errPairingTokenInvalid = "pairing token not valid"
	errSignInRefused       = "sign-in refused"
	errSignInNotNow        = "sign-in is not available now"
	signInRetryAfter       = "5" // seconds, with errSignInNotNow
	errRenewalRefused      = "renewal refused"
)

// PairingToken is a pairing token as the routes show it. Token is set in
// the answer of POST /api/v1/pairing-tokens only.
type PairingToken struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	Token     string    `json:"token,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// pairingRecord is a pairing token as the store keeps it.
type pairingRecord struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (p pairingRecord) view() PairingToken {
	return PairingToken{ID: p.ID, Agent: p.Agent, ExpiresAt: p.ExpiresAt, CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt}
}

// pairingPayload is what a token carries after its prefix, base64url
// without padding.
type pairingPayload struct {
	U string `json:"u"`
	A string `json:"a"`
	S string `json:"s"`
}

// ParsePairingToken reads the admin URL, the account and the secret out of
// a pairing token.
func ParsePairingToken(token string) (adminURL, accountID, secret string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), PairingTokenPrefix)
	if !ok {
		return "", "", "", errors.New("pairing token: wrong prefix")
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return "", "", "", errors.New("pairing token: not base64url")
	}
	var p pairingPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.A == "" || p.S == "" {
		return "", "", "", errors.New("pairing token: malformed")
	}
	return p.U, p.A, p.S, nil
}

func pairingHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (adminServer *AdminServer) pairingRecords(accountID string) ([]pairingRecord, error) {
	var recs []pairingRecord
	if err := adminServer.st.ListScoped(accountID, pairingPrefix, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// deletePairingTokensFor deletes the agent name's pairing tokens.
func (adminServer *AdminServer) deletePairingTokensFor(accountID, agent string) error {
	recs, err := adminServer.pairingRecords(accountID)
	if err != nil {
		return err
	}
	for _, p := range recs {
		if p.Agent == agent {
			if err := adminServer.st.DeleteScoped(accountID, pairingPrefix, p.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// spendPairingToken finds the unexpired token whose secret hashes to hash
// and deletes it, so only the first caller gets it.
func (adminServer *AdminServer) spendPairingToken(accountID, secret string) (pairingRecord, bool) {
	adminServer.pairingMu.Lock()
	defer adminServer.pairingMu.Unlock()
	recs, err := adminServer.pairingRecords(accountID)
	if err != nil {
		return pairingRecord{}, false
	}
	hash := []byte(pairingHash(secret))
	now := time.Now()
	for _, p := range recs {
		if subtle.ConstantTimeCompare([]byte(p.Hash), hash) != 1 {
			continue
		}
		if !now.Before(p.ExpiresAt) {
			return pairingRecord{}, false
		}
		if err := adminServer.st.DeleteScoped(accountID, pairingPrefix, p.ID); err != nil {
			return pairingRecord{}, false
		}
		return p, true
	}
	return pairingRecord{}, false
}

// pairingAdminURL is the URL a token tells a host to pair with.
func (adminServer *AdminServer) pairingAdminURL() string {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return ""
	}
	if u := endpoints[EndpointAgentHTTPS].URL; u != "" {
		return u
	}
	return endpoints[endpointAdmin].URL
}

// CreatePairingToken serves POST /api/v1/pairing-tokens.
func (adminServer *AdminServer) CreatePairingToken(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		return
	}
	var in struct {
		Agent      string `json:"agent"`
		TTLMinutes int    `json:"ttl_minutes"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	if !ValidName(in.Agent) {
		writeErrorJSON(w, http.StatusBadRequest, "agent must be a DNS label")
		return
	}
	ttl := in.TTLMinutes
	if ttl == 0 {
		ttl = defaultPairingTTL
	}
	if ttl < 1 || ttl > maxPairingTTL {
		writeErrorJSON(w, http.StatusBadRequest, "ttl_minutes is between 1 and 1440")
		return
	}
	if a, err := adminServer.st.GetAgentByName(account, in.Agent); err == nil && a.ManagedBy != "" && a.Kind == AgentKindKubernetes {
		writeErrorJSON(w, http.StatusConflict, "a kubernetes agent signs in and does not pair; managed by "+a.ManagedBy)
		return
	}
	secret, err := randomToken()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be made")
		return
	}
	payload, _ := json.Marshal(pairingPayload{U: adminServer.pairingAdminURL(), A: account, S: secret})
	now := time.Now().UTC().Truncate(time.Second)
	rec := pairingRecord{
		ID:        randomHex(8),
		Agent:     in.Agent,
		Hash:      pairingHash(secret),
		ExpiresAt: now.Add(time.Duration(ttl) * time.Minute),
		CreatedBy: c.ID,
		CreatedAt: now,
	}
	// The record outlives its token by a day so a late attempt still
	// finds it expired rather than unknown; both answer the same.
	if err := adminServer.st.PutScopedWithTTL(account, pairingPrefix, rec.ID, rec, time.Duration(ttl)*time.Minute+24*time.Hour); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("pairing token: store failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be stored")
		return
	}
	adminServer.Logger.InfoE().Str("accountID", account).Str("agent", in.Agent).Str("tokenID", rec.ID).Str("by", c.ID).Int("ttlMinutes", ttl).Msg("pairing token created")
	view := rec.view()
	view.Token = PairingTokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
	writeJSONBody(w, http.StatusCreated, view)
}

// GetPairingTokens serves GET /api/v1/pairing-tokens: the tokens neither
// used nor expired, without their secret.
func (adminServer *AdminServer) GetPairingTokens(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		return
	}
	recs, err := adminServer.pairingRecords(account)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the tokens could not be read")
		return
	}
	now := time.Now()
	out := []PairingToken{}
	for _, p := range recs {
		if now.Before(p.ExpiresAt) {
			out = append(out, p.view())
		}
	}
	writeList(w, r, out, func(a, b PairingToken) bool { return a.CreatedAt.After(b.CreatedAt) })
}

// DeletePairingToken serves DELETE /api/v1/pairing-tokens/{id}.
func (adminServer *AdminServer) DeletePairingToken(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	account, ok := adminServer.targetAccount(w, r, c)
	if !ok {
		return
	}
	id := mux.Vars(r)["id"]
	var rec pairingRecord
	deleted := false
	if err := adminServer.st.GetScoped(account, pairingPrefix, id, &rec); err == nil {
		if err := adminServer.st.DeleteScoped(account, pairingPrefix, id); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, "the token could not be deleted")
			return
		}
		deleted = true
		adminServer.Logger.InfoE().Str("accountID", account).Str("tokenID", id).Str("by", c.ID).Msg("pairing token deleted")
	}
	writeJSONBody(w, http.StatusOK, map[string]any{"id": id, "deleted": deleted})
}

// validHostField accepts a hostname or host id: printable, no spaces, at
// most 253 characters.
func validHostField(s string) bool {
	if len(s) > 253 {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// PairAgent serves POST /api/v1/agents/pair (no bearer). A wrong, spent or
// expired token is the same 401. One log line: account, agent, hostname,
// outcome; never the token.
func (adminServer *AdminServer) PairAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Hostname string `json:"hostname"`
		HostID   string `json:"host_id"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	header := AccountIDFromContext(r.Context())
	refuse := func(account, agent, reason string) {
		adminServer.Logger.InfoE().Str("accountID", account).Str("agent", agent).Str("hostname", in.Hostname).Str("outcome", "refused").Str("reason", reason).Msg("agent pairing")
		writeErrorJSON(w, http.StatusUnauthorized, errPairingTokenInvalid)
	}
	if !validHostField(in.Hostname) || !validHostField(in.HostID) {
		writeErrorJSON(w, http.StatusBadRequest, "hostname and host_id are printable, without spaces")
		return
	}
	_, account, secret, err := ParsePairingToken(in.Token)
	if err != nil {
		refuse(header, "", "malformed")
		return
	}
	if header != "" && header != account {
		refuse(header, "", "account")
		return
	}
	if adminServer.intermediateCA == nil {
		adminServer.Logger.Error("agent pairing: no intermediate CA configured")
		writeErrorJSON(w, http.StatusServiceUnavailable, "pairing is not configured")
		return
	}
	rec, ok := adminServer.spendPairingToken(account, secret)
	if !ok {
		refuse(account, "", "token")
		return
	}
	agent, err := adminServer.pairedAgent(account, rec.Agent, in.Hostname, in.HostID)
	if err != nil {
		refuse(account, rec.Agent, "agent")
		return
	}
	certName := in.Hostname
	if certName == "" {
		certName = agent.Name
	}
	ac, err := adminServer.sessionConfiguration(account, agent, certName)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("agent", agent.Name).Msg("agent pairing: configuration failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the configuration could not be issued")
		return
	}
	adminServer.st.touchAgent(account, agent.PublicKey)
	adminServer.Logger.InfoE().Str("accountID", account).Str("agent", agent.Name).Str("hostname", in.Hostname).Str("outcome", "paired").Msg("agent pairing")
	writeJSONBody(w, http.StatusOK, ac)
}

// pairedAgent is the agent a spent token names: the managed host agent or
// the unmanaged agent with the name, created when there is none.
func (adminServer *AdminServer) pairedAgent(accountID, name, hostname, hostID string) (*user.Agent, error) {
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(accountID, name)
	switch {
	case err == nil:
		if agent.ManagedBy != "" && agent.Kind == AgentKindKubernetes {
			return nil, errors.New("a kubernetes agent does not pair")
		}
	case errors.Is(err, errAgentNotFound):
		kp, err := adminServer.st.GetAccountKeyPair(accountID)
		if err != nil {
			return nil, err
		}
		key := hostID
		if key == "" {
			key = name
		}
		agent, err = user.NewAgent(&user.UserConfig{
			AccountID: accountID,
			HostID:    adminServer.st.freeAgentKey(accountID, key),
			Hostname:  hostname,
		}, kp)
		if err != nil {
			return nil, err
		}
		agent.Name = name
	default:
		return nil, err
	}
	if agent.Kind == "" {
		agent.Kind = AgentKindHost
	}
	if hostname != "" {
		agent.Hostname = hostname
	}
	if agent.PairedAt.IsZero() {
		agent.PairedAt = time.Now().UTC()
	}
	if err := adminServer.st.PutAgent(accountID, agent); err != nil {
		return nil, err
	}
	return agent, nil
}

// SignInAgent serves POST /api/v1/agents/signin (no bearer): the host's
// verifier names a managed kubernetes agent and the agent gets its
// configuration.
func (adminServer *AdminServer) SignInAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind       string `json:"kind"`
		Credential string `json:"credential"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	refuse := func(account, agent, reason string) {
		adminServer.Logger.InfoE().Str("accountID", account).Str("agent", agent).Str("outcome", "refused").Str("reason", reason).Msg("agent sign-in")
		writeErrorJSON(w, http.StatusUnauthorized, errSignInRefused)
	}
	v := adminServer.signInVerifier()
	if v == nil {
		refuse("", "", "no verifier")
		return
	}
	if in.Kind != AgentKindKubernetes || in.Credential == "" {
		refuse("", "", "kind")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	account, name, err := v.VerifySignIn(ctx, in.Kind, in.Credential)
	if errors.Is(err, ErrSignInUnavailable) {
		// Nor is this one's text, for the same reason as below.
		adminServer.Logger.InfoE().Str("outcome", "unavailable").Msg("agent sign-in")
		w.Header().Set("Retry-After", signInRetryAfter)
		writeErrorJSON(w, http.StatusServiceUnavailable, errSignInNotNow)
		return
	}
	if err != nil {
		// The verifier's error is not logged: it may quote the credential.
		refuse("", "", "verifier")
		return
	}
	agent, err := adminServer.signedInAgent(account, name)
	if err != nil {
		refuse(account, name, "agent")
		return
	}
	ac, err := adminServer.sessionConfiguration(account, agent, agent.Name)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("agent", agent.Name).Msg("agent sign-in: configuration failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the configuration could not be issued")
		return
	}
	adminServer.st.touchAgent(account, agent.PublicKey)
	adminServer.Logger.InfoE().Str("accountID", account).Str("agent", agent.Name).Str("outcome", "signed in").Msg("agent sign-in")
	writeJSONBody(w, http.StatusOK, ac)
}

func (adminServer *AdminServer) signedInAgent(accountID, name string) (*user.Agent, error) {
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(accountID, name)
	if err != nil {
		return nil, err
	}
	if agent.ManagedBy == "" || agent.Kind != AgentKindKubernetes {
		return nil, errors.New("not a managed kubernetes agent")
	}
	if agent.PairedAt.IsZero() {
		agent.PairedAt = time.Now().UTC()
		if err := adminServer.st.PutAgent(accountID, agent); err != nil {
			return nil, err
		}
	}
	return agent, nil
}

// RenewResponse is the answer of POST /api/v1/agents/renew.
type RenewResponse struct {
	JWT          string    `json:"jwt"`
	JWTExpiresAt time.Time `json:"jwt_expires_at"`
}

// RenewAgent serves POST /api/v1/agents/renew for a paired host, with a
// RenewProof of its seed as the body. With the agent's JWT as bearer the
// bearer must also authenticate and name the proof's key; without one (a
// JWT that has expired) the proof alone renews. A kubernetes agent never
// renews: it signs in again.
func (adminServer *AdminServer) RenewAgent(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		adminServer.auth.BearerViewer(adminServer.renewWithBearer)(w, r)
		return
	}
	adminServer.renewWithProof(w, r)
}

// renewRefusal answers a refused renewal with its one error and logs the
// reason, never the body.
func (adminServer *AdminServer) renewRefusal(w http.ResponseWriter, account, reason string) {
	adminServer.Logger.InfoE().Str("accountID", account).Str("outcome", "refused").Str("reason", reason).Msg("agent renewal")
	writeErrorJSON(w, http.StatusUnauthorized, errRenewalRefused)
}

func (adminServer *AdminServer) renewWithBearer(w http.ResponseWriter, r *http.Request) {
	account := AccountIDFromContext(r.Context())
	agent, err := adminServer.st.GetAgentByPublicKey(account, UserIDFromContext(r.Context()))
	if err != nil {
		adminServer.renewRefusal(w, account, "agent")
		return
	}
	if agent.Kind == AgentKindKubernetes {
		adminServer.renewRefusal(w, account, "kind")
		return
	}
	in, ok := readRenewProof(w, r)
	if !ok || in.PublicKey != agent.PublicKey {
		adminServer.renewRefusal(w, account, "proof")
		return
	}
	if reason := adminServer.checkRenewProof(in); reason != "" {
		adminServer.renewRefusal(w, account, reason)
		return
	}
	adminServer.renewFor(w, account, agent, "bearer and proof")
}

// RenewProof is the body of a renewal: the nkey signature of
// "renew:{public_key}:{at}", base64url.
type RenewProof struct {
	PublicKey string `json:"public_key"`
	At        string `json:"at"`
	Signature string `json:"signature"`
}

// RenewProofMessage is what a host signs with its seed to renew.
func RenewProofMessage(publicKey, at string) []byte {
	return []byte("renew:" + publicKey + ":" + at)
}

// readRenewProof decodes the body as a RenewProof; an empty or malformed
// body is no proof.
func readRenewProof(w http.ResponseWriter, r *http.Request) (RenewProof, bool) {
	var in RenewProof
	if r.Body == nil {
		return in, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, agentRequestLimit)).Decode(&in); err != nil {
		return in, false
	}
	return in, in.PublicKey != ""
}

// checkRenewProof verifies a proof's time and signature, and that it is used
// for the first time (spending it). It answers the reason of a refusal, or
// "". Call it once the agent has been found.
func (adminServer *AdminServer) checkRenewProof(in RenewProof) string {
	at, err := time.Parse(time.RFC3339, in.At)
	if err != nil {
		return "at"
	}
	if d := time.Since(at); d > renewProofWindow || d < -renewProofWindow {
		return "at"
	}
	sig, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(in.Signature, "="))
	if err != nil {
		return "signature"
	}
	pub, err := nkeys.FromPublicKey(in.PublicKey)
	if err != nil || pub.Verify(RenewProofMessage(in.PublicKey, in.At), sig) != nil {
		return "signature"
	}
	if !adminServer.firstProof(in.PublicKey + ":" + in.At) {
		return "replay"
	}
	return ""
}

func (adminServer *AdminServer) renewWithProof(w http.ResponseWriter, r *http.Request) {
	var in RenewProof
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	account := AccountIDFromContext(r.Context())
	if account == "" {
		adminServer.renewRefusal(w, account, "account")
		return
	}
	agent, err := adminServer.st.GetAgentByPublicKey(account, in.PublicKey)
	if err != nil {
		adminServer.renewRefusal(w, account, "agent")
		return
	}
	if agent.Kind == AgentKindKubernetes {
		adminServer.renewRefusal(w, account, "kind")
		return
	}
	if reason := adminServer.checkRenewProof(in); reason != "" {
		adminServer.renewRefusal(w, account, reason)
		return
	}
	adminServer.renewFor(w, account, agent, "proof")
}

// firstProof reports whether a renewal proof is used for the first time
// within its window.
func (adminServer *AdminServer) firstProof(key string) bool {
	adminServer.pairingMu.Lock()
	defer adminServer.pairingMu.Unlock()
	now := time.Now()
	if adminServer.renewProofs == nil {
		adminServer.renewProofs = map[string]time.Time{}
	}
	for k, t := range adminServer.renewProofs {
		if now.Sub(t) > 2*renewProofWindow {
			delete(adminServer.renewProofs, k)
		}
	}
	if _, seen := adminServer.renewProofs[key]; seen {
		return false
	}
	adminServer.renewProofs[key] = now
	return true
}

func (adminServer *AdminServer) renewFor(w http.ResponseWriter, account string, agent *user.Agent, how string) {
	token, expires, err := adminServer.issueAgentJWT(account, agent)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("agent", agent.Name).Msg("agent renewal: issue failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be issued")
		return
	}
	adminServer.st.touchAgent(account, agent.PublicKey)
	adminServer.Logger.InfoE().Str("accountID", account).Str("agent", agent.DisplayName()).Str("with", how).Str("outcome", "renewed").Msg("agent renewal")
	writeJSONBody(w, http.StatusOK, RenewResponse{JWT: token, JWTExpiresAt: expires})
}
