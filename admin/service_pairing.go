package admin

import (
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/user"
	"github.com/gorilla/mux"
)

// The first credentials of a service process and their renewal
// (docs/INSTALLATION.md), the way an agent gets its own (pairing.go). A
// pairing token, a sign-in's credential, a seed, a JWT and a certificate's
// key never reach a log or an error, and the store keeps the SHA-256 of a
// token's secret part alone. The seeds are in the answers of a pairing and a
// sign-in and in no other.

const (
	// ServicePairingTokenPrefix starts every pairing token of a service
	// process.
	ServicePairingTokenPrefix = "bbs1."

	servicePairingPrefix = "servicepairing"
)

// servicePairingID is the form of a token's id (randomHex(8)).
var servicePairingID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ServicePairingToken is a pairing token of a service process as the routes
// show it. Token is set in the answer of POST
// /api/v1/services/pairing-tokens only.
type ServicePairingToken struct {
	ID        string    `json:"id"`
	Process   string    `json:"process"`
	Token     string    `json:"token,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// servicePairingRecord is one as the store keeps it.
type servicePairingRecord struct {
	ID        string    `json:"id"`
	Process   string    `json:"process"`
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (p servicePairingRecord) view() ServicePairingToken {
	return ServicePairingToken{ID: p.ID, Process: p.Process, ExpiresAt: p.ExpiresAt, CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt}
}

// servicePairingPayload is what a token carries after its prefix, base64url
// without padding.
type servicePairingPayload struct {
	U string `json:"u"`
	P string `json:"p"`
	S string `json:"s"`
}

func newServicePairingToken(adminURL, process, secret string) string {
	payload, _ := json.Marshal(servicePairingPayload{U: adminURL, P: process, S: secret})
	return ServicePairingTokenPrefix + base64.RawURLEncoding.EncodeToString(payload)
}

// ParseServicePairingToken reads the admin URL, the process and the secret
// out of a pairing token of a service process. Its errors never quote it.
func ParseServicePairingToken(token string) (adminURL, process, secret string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), ServicePairingTokenPrefix)
	if !ok {
		return "", "", "", errors.New("service pairing token: wrong prefix")
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return "", "", "", errors.New("service pairing token: not base64url")
	}
	var p servicePairingPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.P == "" || p.S == "" {
		return "", "", "", errors.New("service pairing token: malformed")
	}
	return p.U, p.P, p.S, nil
}

func (adminServer *AdminServer) servicePairingRecords() ([]servicePairingRecord, error) {
	var recs []servicePairingRecord
	err := adminServer.st.ListScoped(adminServer.AdminAccountID(), servicePairingPrefix, &recs)
	return recs, err
}

// CreateServicePairingToken serves POST /api/v1/services/pairing-tokens.
func (adminServer *AdminServer) CreateServicePairingToken(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	var in struct {
		Process    string `json:"process"`
		TTLMinutes int    `json:"ttl_minutes"`
	}
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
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
	process, ok := adminServer.processes.find(in.Process)
	switch {
	case !ok:
		writeErrorJSON(w, http.StatusNotFound, "no such service process")
		return
	case process.kind != AgentKindHost:
		writeErrorJSON(w, http.StatusConflict, "this service process does not pair")
		return
	}
	secret, err := randomToken()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be made")
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	rec := servicePairingRecord{
		ID:        randomHex(8),
		Process:   process.name,
		Hash:      pairingHash(secret),
		ExpiresAt: now.Add(time.Duration(ttl) * time.Minute),
		CreatedBy: c.ID,
		CreatedAt: now,
	}
	if err := adminServer.st.PutScopedWithTTL(adminServer.AdminAccountID(), servicePairingPrefix, rec.ID, rec, time.Duration(ttl)*time.Minute+24*time.Hour); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("service pairing token: store failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be stored")
		return
	}
	adminServer.Logger.InfoE().Str("process", rec.Process).Str("tokenID", rec.ID).Str("by", c.ID).Int("ttlMinutes", ttl).Msg("service pairing token created")
	view := rec.view()
	view.Token = newServicePairingToken(adminServer.serviceAdminURL(), rec.Process, secret)
	writeJSONBody(w, http.StatusCreated, view)
}

// GetServicePairingTokens serves GET /api/v1/services/pairing-tokens: the
// tokens neither used nor expired, without their secret.
func (adminServer *AdminServer) GetServicePairingTokens(w http.ResponseWriter, r *http.Request) {
	recs, err := adminServer.servicePairingRecords()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the tokens could not be read")
		return
	}
	now := time.Now()
	out := []ServicePairingToken{}
	for _, p := range recs {
		if now.Before(p.ExpiresAt) {
			out = append(out, p.view())
		}
	}
	writeList(w, r, out, func(a, b ServicePairingToken) bool { return a.CreatedAt.After(b.CreatedAt) })
}

// DeleteServicePairingToken serves DELETE /api/v1/services/pairing-tokens/{id}.
func (adminServer *AdminServer) DeleteServicePairingToken(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	id := mux.Vars(r)["id"]
	if !servicePairingID.MatchString(id) {
		// Perhaps the token itself, pasted in the place of its id: the
		// request line names the route's template and not the path.
		logger.LogPath(r, "/api/v1/services/pairing-tokens/{id}")
		writeJSONBody(w, http.StatusOK, map[string]any{"id": id, "deleted": false})
		return
	}
	account := adminServer.AdminAccountID()
	// With the spending of a token, so that one is either used or deleted.
	adminServer.pairingMu.Lock()
	defer adminServer.pairingMu.Unlock()
	var rec servicePairingRecord
	err := adminServer.st.GetScoped(account, servicePairingPrefix, id, &rec)
	if err != nil && !notOnRecord(err) {
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be read")
		return
	}
	if err == nil {
		if err := adminServer.st.DeleteScoped(account, servicePairingPrefix, id); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, "the token could not be deleted")
			return
		}
		adminServer.Logger.InfoE().Str("process", rec.Process).Str("tokenID", id).Str("by", c.ID).Msg("service pairing token deleted")
	}
	writeJSONBody(w, http.StatusOK, map[string]any{"id": id, "deleted": err == nil})
}

// spendServicePairingToken finds the unexpired token of the process whose
// secret hashes to hash and deletes it, so only the first caller gets it.
func (adminServer *AdminServer) spendServicePairingToken(process, secret string) (bool, error) {
	adminServer.pairingMu.Lock()
	defer adminServer.pairingMu.Unlock()
	recs, err := adminServer.servicePairingRecords()
	if err != nil {
		return false, err
	}
	hash := []byte(pairingHash(secret))
	now := time.Now()
	for _, p := range recs {
		if subtle.ConstantTimeCompare([]byte(p.Hash), hash) != 1 {
			continue
		}
		if p.Process != process || !now.Before(p.ExpiresAt) {
			return false, nil
		}
		if err := adminServer.st.DeleteScoped(adminServer.AdminAccountID(), servicePairingPrefix, p.ID); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// refusedOverNATS answers a request the NATS bridge delivered and reports
// true: the routes whose answer is a process's credentials are asked over
// HTTPS alone, since an answer over NATS is a message of the account.
func refusedOverNATS(w http.ResponseWriter, r *http.Request) bool {
	if requestTransport(r) != natsapi.TransportNATS {
		return false
	}
	writeErrorJSON(w, http.StatusForbidden, "a service process's credentials are asked for over HTTPS")
	return true
}

// PairService serves POST /api/v1/services/pair (no bearer): the first
// caller with a token gets the credentials of the one process it was made
// for. A wrong, spent or expired token is the same 401.
func (adminServer *AdminServer) PairService(w http.ResponseWriter, r *http.Request) {
	if refusedOverNATS(w, r) {
		return
	}
	var in client.ServicePairRequest
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	if !validHostField(in.Hostname) {
		writeErrorJSON(w, http.StatusBadRequest, "hostname is printable, without spaces")
		return
	}
	line := func(process string, services []string, outcome, reason string) {
		e := adminServer.Logger.InfoE()
		if outcome == "refused" || outcome == "unavailable" {
			e = adminServer.Logger.RefusedE(r)
		}
		e = e.Str("process", process).Strs("services", services).Str("hostname", logger.RedactKeys(in.Hostname)).Str("outcome", outcome)
		if reason != "" {
			e = e.Str("reason", reason)
		}
		e.Msg("service pairing")
	}
	refuse := func(process, reason string) {
		line(process, nil, "refused", reason)
		writeErrorJSON(w, http.StatusUnauthorized, errPairingTokenInvalid)
	}
	if !adminServer.processes.ready() {
		line("", nil, "unavailable", "")
		answerNotNow(w, errProcessesNotNow)
		return
	}
	_, name, secret, err := ParseServicePairingToken(in.Token)
	if err != nil {
		refuse("", "malformed")
		return
	}
	ok, err := adminServer.spendServicePairingToken(name, secret)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("service pairing: the tokens could not be read")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be read")
		return
	}
	if !ok {
		// The name is the caller's own word and is not logged.
		refuse("", "token")
		return
	}
	process, ok := adminServer.processes.find(name)
	if !ok || process.kind != AgentKindHost {
		refuse(name, "process")
		return
	}
	configuration, err := adminServer.serviceConfiguration(process)
	if errors.Is(err, errServiceGone) {
		refuse(name, "service")
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("process", name).Msg("service pairing: configuration failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the configuration could not be issued")
		return
	}
	adminServer.processJoined(configuration, in.Hostname)
	line(name, serviceNames(configuration), "paired", "")
	writeJSONBody(w, http.StatusOK, configuration)
}

// SignInService serves POST /api/v1/services/signin (no bearer): the host's
// verifier names the process, which gets its credentials. What cannot be
// judged now is a 503 and never a refusal.
func (adminServer *AdminServer) SignInService(w http.ResponseWriter, r *http.Request) {
	if refusedOverNATS(w, r) {
		return
	}
	var in client.ServiceSignInRequest
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	line := func(process string, services []string, outcome, reason string) {
		e := adminServer.Logger.InfoE()
		if outcome == "refused" || outcome == "unavailable" {
			e = adminServer.Logger.RefusedE(r)
		}
		e = e.Str("process", process).Strs("services", services).Str("outcome", outcome)
		if reason != "" {
			e = e.Str("reason", reason)
		}
		e.Msg("service sign-in")
	}
	refuse := func(process, reason string) {
		line(process, nil, "refused", reason)
		writeErrorJSON(w, http.StatusUnauthorized, errSignInRefused)
	}
	notNow := func() {
		line("", nil, "unavailable", "")
		answerNotNow(w, errSignInNotNow)
	}
	if !adminServer.processes.ready() {
		notNow()
		return
	}
	if in.Kind != AgentKindKubernetes || in.Credential == "" {
		refuse("", "kind")
		return
	}
	if !adminServer.processes.signsIn() {
		refuse("", "no process signs in")
		return
	}
	v := adminServer.processes.signInVerifier()
	if v == nil {
		// A process of the set signs in and nobody can judge it yet: the
		// host names the set first and the verifier after it.
		notNow()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	name, err := v.VerifyServiceSignIn(ctx, in.Kind, in.Credential)
	if errors.Is(err, ErrSignInUnavailable) {
		notNow()
		return
	}
	if err != nil {
		// The verifier's error is not logged: it may quote the credential.
		refuse("", "verifier")
		return
	}
	process, ok := adminServer.processes.find(name)
	if !ok || process.kind != AgentKindKubernetes {
		refuse(name, "process")
		return
	}
	configuration, err := adminServer.serviceConfiguration(process)
	if errors.Is(err, errServiceGone) {
		refuse(name, "service")
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("process", name).Msg("service sign-in: configuration failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the configuration could not be issued")
		return
	}
	adminServer.processJoined(configuration, "")
	line(name, serviceNames(configuration), "signed in", "")
	writeJSONBody(w, http.StatusOK, configuration)
}

// RenewService serves POST /api/v1/services/renew. It carries no bearer: the
// body is the proof. The identity whose key signed is renewed, in the
// account the header names and it belongs to, with what the host names for
// it now. Nothing else of the request is read: not a bearer, not a query,
// and no field that would name a service or ask for a permission.
func (adminServer *AdminServer) RenewService(w http.ResponseWriter, r *http.Request) {
	if refusedOverNATS(w, r) {
		return
	}
	var in client.ServiceRenewRequest
	if !decodeJSONBody(w, r, agentRequestLimit, &in) {
		return
	}
	account := r.Header.Get("X-Blackbox-AccountID")
	refuse := func(id processIdentity, reason string) {
		var services []string
		if id.Service != "" {
			services = []string{id.Service}
		}
		adminServer.Logger.RefusedE(r).Str("process", id.Process).Strs("services", services).Str("outcome", "refused").Str("reason", reason).Msg("service renewal")
		writeErrorJSON(w, http.StatusUnauthorized, errRenewalRefused)
	}
	if !adminServer.processes.ready() {
		adminServer.Logger.RefusedE(r).Str("outcome", "unavailable").Msg("service renewal")
		answerNotNow(w, errProcessesNotNow)
		return
	}
	id, ok := adminServer.st.processIdentity(account, in.PublicKey)
	if !ok || id.Kind == "" {
		refuse(processIdentity{}, "process")
		return
	}
	if reason := adminServer.checkRenewProof(in.RenewProof); reason != "" {
		refuse(id, reason)
		return
	}
	credentials, err := adminServer.issueServiceCredentials(id)
	if errors.Is(err, errServiceGone) {
		refuse(id, "service")
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("process", id.Process).Str("service", id.Service).Msg("service renewal: issue failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the token could not be issued")
		return
	}
	out := client.ServiceRenewResponse{JWT: credentials.JWT, JWTExpiresAt: credentials.JWTExpiresAt, Capabilities: credentials.Capabilities}
	if in.Certificate && adminServer.intermediateCA != nil {
		tls, err := adminServer.serviceCertificate(id.Process)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("process", id.Process).Msg("service renewal: the certificate could not be issued")
			writeErrorJSON(w, http.StatusInternalServerError, "the certificate could not be issued")
			return
		}
		out.Certificate, out.PrivateKey, out.CertificateExpiresAt = tls.certificate, tls.key, tls.expires
	}
	adminServer.Logger.InfoE().Str("process", id.Process).Strs("services", []string{id.Service}).Bool("certificate", out.Certificate != "").Str("outcome", "renewed").Msg("service renewal")
	writeJSONBody(w, http.StatusOK, out)
}

// errServiceGone is an identity of the set that is no longer on record: an
// administrator deleted it. The host's next start makes another one.
var errServiceGone = errors.New("admin: the service is not on record")

// serviceAdminURL is where a service process reaches the admin server.
func (adminServer *AdminServer) serviceAdminURL() string {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return ""
	}
	return endpoints[endpointAdmin].URL
}

// serviceConfiguration is what a pairing and a sign-in hand a process: its
// identities, each with its seed and a JWT of its own, and a client
// certificate when the admin server has an authority to issue one.
func (adminServer *AdminServer) serviceConfiguration(process namedProcess) (*client.ServiceConfiguration, error) {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return nil, err
	}
	out := &client.ServiceConfiguration{
		Process:       process.name,
		AdminURL:      endpoints[endpointAdmin].URL,
		ControllerURL: endpoints[endpointController].URL,
		AdminAccount:  adminServer.AdminAccountID(),
		Services:      []client.ServiceCredentials{},
	}
	for _, key := range process.keys {
		id, ok := adminServer.st.processIdentity(key.accountID, key.publicKey)
		if !ok || id.Process != process.name {
			return nil, errServiceGone
		}
		credentials, err := adminServer.issueServiceCredentials(id)
		if err != nil {
			return nil, err
		}
		out.Services = append(out.Services, *credentials)
	}
	if adminServer.intermediateCA == nil {
		return out, nil
	}
	tls, err := adminServer.serviceCertificate(process.name)
	if err != nil {
		return nil, err
	}
	chain, err := adminServer.intermediateCA.Chain()
	if err != nil {
		return nil, err
	}
	out.Certificate, out.PrivateKey, out.CertificateExpiresAt = tls.certificate, tls.key, tls.expires
	out.CA = string(chain)
	return out, nil
}

// issueServiceCredentials signs a JWT for an identity of the set, with the
// lists the host names for it and no others: what the service's record says
// of permissions is not read. The answer has the seed; only a pairing and a
// sign-in pass it on.
func (adminServer *AdminServer) issueServiceCredentials(id processIdentity) (*client.ServiceCredentials, error) {
	service, err := adminServer.recordedService(id)
	if err != nil {
		return nil, err
	}
	kp, err := adminServer.st.GetAccountKeyPair(id.AccountID)
	if err != nil {
		return nil, err
	}
	expires := time.Now().Add(ServiceJWTLifetime).Truncate(time.Second).UTC()
	token, err := service.IssueToken(kp, user.ServiceProcessPermissions(id.Permissions, service.PublicKey, service.Name), expires)
	if err != nil {
		return nil, err
	}
	// Read again once it is signed: a deletion revokes what was issued up to
	// its own moment, and a JWT signed after it from the record read before
	// would outlive it.
	if _, err := adminServer.recordedService(id); err != nil {
		return nil, err
	}
	return &client.ServiceCredentials{
		Service:      id.Service,
		AccountID:    id.AccountID,
		PublicKey:    service.PublicKey,
		Seed:         service.Seed,
		JWT:          token,
		JWTExpiresAt: expires,
		Capabilities: id.Capabilities,
	}, nil
}

// recordedService is the service user of an identity as it is on record now,
// errServiceGone when it is not.
func (adminServer *AdminServer) recordedService(id processIdentity) (*user.Service, error) {
	service, err := adminServer.st.serviceByPublicKey(id.AccountID, id.PublicKey)
	if err != nil {
		return nil, err
	}
	if service == nil || service.Name != id.Service {
		return nil, errServiceGone
	}
	return service, nil
}

type servicePair struct {
	certificate, key string // PEM
	expires          time.Time
}

// serviceCertificate issues a process's client certificate, svc-{process},
// from the intermediate authority: extended key usage clientAuth alone, so
// it serves TLS for no name. It answers the leaf with its intermediate, as
// addAgentTLS does. The key is the leaf's; the authority's own never leaves
// this process.
func (adminServer *AdminServer) serviceCertificate(process string) (servicePair, error) {
	name := "svc-" + process
	certificate, key, err := adminServer.intermediateCA.NewClientCertificate(name, []string{name})
	if err != nil {
		return servicePair{}, err
	}
	block, _ := pem.Decode(certificate)
	if block == nil {
		return servicePair{}, errors.New("admin: the issued certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return servicePair{}, err
	}
	intermediate, err := pki.ParseCertificateX509ToPEM(adminServer.intermediateCA.Certificate)
	if err != nil {
		return servicePair{}, err
	}
	return servicePair{
		certificate: strings.TrimRight(string(certificate), "\n") + "\n" + string(intermediate),
		key:         string(key),
		expires:     leaf.NotAfter.UTC(),
	}, nil
}

func serviceNames(c *client.ServiceConfiguration) []string {
	out := make([]string, 0, len(c.Services))
	for _, s := range c.Services {
		out = append(out, s.Service)
	}
	return out
}
