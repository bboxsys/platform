package admin

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/user"
)

// Agent names, the callers of the agent and secret routes, last seen, and
// the configuration pairing and sign-in hand an agent
// (docs/AGENT_PAIRING_AND_SECRETS.md).

// Service endpoint kinds an agent outside the cluster reaches the control
// plane through. Each is optional; without any of the three an agent uses
// controller_service and admin_service.
const (
	EndpointAgentNATS      = "agent_nats"
	EndpointAgentWebsocket = "agent_websocket"
	EndpointAgentHTTPS     = "agent_https"

	endpointController = "controller_service"
	endpointAdmin      = "admin_service"
)

var (
	// ErrAgentNameTaken is returned when another agent of the account has
	// the name.
	ErrAgentNameTaken = errors.New("admin: the agent name is taken in the account")
	// ErrAgentNameInvalid is returned for a name that is not a DNS label.
	ErrAgentNameInvalid = errors.New("admin: an agent name is a DNS label")
	// ErrAgentNotManaged is returned by DeleteManagedAgent for an agent the
	// console or a pairing created.
	ErrAgentNotManaged = errors.New("admin: the agent is not managed")
	// ErrSignInUnavailable is what a SignInVerifier returns, wrapped or not,
	// when it cannot tell yet whose the credential is: it is not ready, or
	// what it asks does not answer. The sign-in is a 503 then and not a
	// refusal, which an agent takes for the loss of its identity.
	ErrSignInUnavailable = errors.New("admin: the sign-in cannot be judged now")
	errAgentNotFound     = errors.New("admin: no such agent")
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName reports whether s is a DNS label: what an agent and a secret
// are named.
func ValidName(s string) bool {
	return dnsLabel.MatchString(s)
}

// nameFrom turns a hostname or host id into a DNS label, "agent" when
// nothing of it is left.
func nameFrom(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= 50 {
			break
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		return "agent"
	}
	return name
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// GetAgentByName returns the agent of the account with the name.
func (s *Store) GetAgentByName(accountID, name string) (*user.Agent, error) {
	agents, err := s.GetAgents(accountID)
	if err != nil {
		return nil, err
	}
	for i := range *agents {
		if a := &(*agents)[i]; a.Name == name && name != "" {
			return a, nil
		}
	}
	return nil, errAgentNotFound
}

// GetAgentByPublicKey returns the agent of the account with the NATS
// public key.
func (s *Store) GetAgentByPublicKey(accountID, publicKey string) (*user.Agent, error) {
	agents, err := s.GetAgents(accountID)
	if err != nil {
		return nil, err
	}
	for i := range *agents {
		if a := &(*agents)[i]; a.PublicKey == publicKey && publicKey != "" {
			return a, nil
		}
	}
	return nil, errAgentNotFound
}

// assignAgentName gives a new agent its name: the one asked for, which
// must be a free DNS label, or one made from its hostname or host id, with
// a suffix when another agent has it. The caller holds agentNames.
func (s *Store) assignAgentName(accountID, asked, hostname, hostID string) (string, error) {
	agents, err := s.GetAgents(accountID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, a := range *agents {
		taken[a.Name] = true
	}
	if asked != "" {
		if !ValidName(asked) {
			return "", ErrAgentNameInvalid
		}
		if taken[asked] {
			return "", ErrAgentNameTaken
		}
		return asked, nil
	}
	base := hostname
	if base == "" {
		base = hostID
	}
	name := nameFrom(base)
	for i := 2; taken[name]; i++ {
		name = nameFrom(base) + "-" + itoa(i)
	}
	return name, nil
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// freeAgentKey returns the store key (host id) a new agent can take: the
// one wanted when no agent of the account has it, else a generated one.
func (s *Store) freeAgentKey(accountID, want string) string {
	if want != "" {
		if _, err := s.GetAgentByHostID(accountID, want); err != nil {
			return want
		}
	}
	return "agent-" + randomHex(8)
}

// agentSeen is the last time an agent paired, signed in, renewed, read its
// section or a secret, or reported its status.
type agentSeen struct {
	At time.Time `json:"at"`
}

const lastSeenPrefix = "lastseen"

// touchAgent records that the agent with the public key was seen now.
func (s *Store) touchAgent(accountID, publicKey string) {
	_ = s.PutScoped(accountID, lastSeenPrefix, publicKey, agentSeen{At: time.Now().UTC()})
}

// agentLastSeen returns when the agent was seen last, zero when never.
func (s *Store) agentLastSeen(accountID, publicKey string) time.Time {
	var seen agentSeen
	if err := s.GetScoped(accountID, lastSeenPrefix, publicKey, &seen); err != nil {
		return time.Time{}
	}
	return seen.At
}

// idCaller is who sent a bearer-authenticated request to an agent or
// secret route.
type idCaller struct {
	Account   string
	PublicKey string
	// Kind is IdentityKindUser, IdentityKindAgent, IdentityKindService or
	// IdentityKindUnknown (a valid token whose identity is not on record).
	Kind string
	// ID is a user's store id, else the public key.
	ID   string
	Name string
	// Admin is a user with the administrator role in Account; Super is
	// one whose Account is the ADMIN account. Agents and services are neither,
	// whatever their roles.
	Admin bool
	Super bool
	// KeyID is the id of the API key that authenticated the request, ""
	// for a sign-in's token. A key is never Admin or Super.
	KeyID string
	agent *user.Agent
}

// callerOf resolves the caller of a request the Bearer middleware passed.
func (adminServer *AdminServer) callerOf(r *http.Request) idCaller {
	account := AccountIDFromContext(r.Context())
	pk := UserIDFromContext(r.Context())
	c := idCaller{Account: account, PublicKey: pk, ID: pk, Kind: IdentityKindUnknown, KeyID: APIKeyFromContext(r.Context())}
	if account == "" || pk == "" {
		return c
	}
	u, err := adminServer.st.GetUserByPublicKey(account, pk)
	if err != nil || u == nil || u.PublicKey != pk {
		return c
	}
	if u.Email != "" {
		c.Kind = IdentityKindUser
		c.ID = u.ID
		if c.ID == "" {
			c.ID = account + ":" + u.Email
		}
		c.Name = UserDisplayName(u)
		// A key never administers, whatever its holder's roles.
		if c.KeyID == "" {
			c.Admin = user.HasRole(u.Roles, user.RoleAdministrator)
			c.Super = adminServer.superAdministrator(account, u)
		}
		return c
	}
	if a, err := adminServer.st.GetAgentByPublicKey(account, pk); err == nil {
		c.Kind = IdentityKindAgent
		c.Name = a.DisplayName()
		c.agent = a
		return c
	}
	c.Kind = IdentityKindService
	c.Name = u.FirstName
	return c
}

// onRecord reports whether the caller's identity is in the store: a
// deleted identity's token still validates until it expires.
func (c idCaller) onRecord() bool { return c.Kind != IdentityKindUnknown }

// manages reports whether the caller administers accountID: a super
// administrator for any account, an account administrator for their own.
func (c idCaller) manages(accountID string) bool {
	return c.Kind == IdentityKindUser && (c.Super || (c.Admin && c.Account == accountID))
}

// targetAccount is the account a management route works on: the caller's,
// or for a super administrator the one named by ?account_id=. ok is false
// (and the answer written) when the account does not exist or the caller
// does not administer it.
func (adminServer *AdminServer) targetAccount(w http.ResponseWriter, r *http.Request, c idCaller) (string, bool) {
	account := c.Account
	if c.Super {
		if q := r.URL.Query().Get("account_id"); q != "" {
			account = q
		}
	}
	if !c.manages(account) {
		writeErrorJSON(w, http.StatusForbidden, "an account administrator is required")
		return "", false
	}
	if a, err := adminServer.st.GetAccountByID(account); err != nil || a.ID == "" {
		writeErrorJSON(w, http.StatusNotFound, "account not found")
		return "", false
	}
	return account, true
}

// requestTransport is "nats" for a request the NATS bridge delivered and
// "https" for every other. The bridge sets X-Transport and a RemoteAddr of
// nats:{account}; a request over HTTPS can set the header but never the
// address.
func requestTransport(r *http.Request) string {
	if r.Header.Get(natsapi.HeaderTransport) == natsapi.TransportNATS && strings.HasPrefix(r.RemoteAddr, natsapi.TransportNATS+":") {
		return natsapi.TransportNATS
	}
	return user.TransportHTTPS
}

func writeJSONBody(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErrorJSON answers {"error": msg}.
func writeErrorJSON(w http.ResponseWriter, status int, msg string) {
	writeJSONBody(w, status, map[string]string{"error": msg})
}

// decodeJSONBody reads a JSON body of at most limit bytes into v and
// answers 400 itself when it cannot.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := dec.Decode(v); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "the request body is not the expected JSON")
		return false
	}
	return true
}

// agentLifetime is how long a JWT issued to an agent of the kind lasts.
func agentLifetime(kind string) time.Duration {
	if kind == AgentKindKubernetes {
		return KubernetesJWTLifetime
	}
	return HostJWTLifetime
}

// issueAgentJWT signs a JWT for the agent that expires after its kind's
// lifetime, with the session subjects added to its permissions.
func (adminServer *AdminServer) issueAgentJWT(accountID string, agent *user.Agent) (string, time.Time, error) {
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(agentLifetime(agent.Kind)).Truncate(time.Second).UTC()
	token, err := agent.IssueToken(kp, user.AgentSessionPermissionsFor(agent.Permissions, agent.PublicKey), expires)
	return token, expires, err
}

// agentAccessVersion is the version of the access (user.AccessVersion) of the
// JWT issueAgentJWT would sign for the agent now.
func agentAccessVersion(agent *user.Agent) string {
	return agent.AccessVersion(user.AgentSessionPermissionsFor(agent.Permissions, agent.PublicKey))
}

// agentTransports lists the ways to the control plane for an agent of the
// kind, in the order it tries them, and the admin URL (the https one).
func agentTransports(endpoints map[string]ServiceEndpoint, kind string) ([]user.Transport, string) {
	var ts []user.Transport
	if kind != AgentKindKubernetes {
		if u := endpoints[EndpointAgentNATS].URL; u != "" {
			ts = append(ts, user.Transport{Kind: user.TransportNATS, URL: u, HandshakeFirst: true})
		}
		if u := endpoints[EndpointAgentWebsocket].URL; u != "" {
			ts = append(ts, user.Transport{Kind: user.TransportWebsocket, URL: u})
		}
		if u := endpoints[EndpointAgentHTTPS].URL; u != "" {
			ts = append(ts, user.Transport{Kind: user.TransportHTTPS, URL: u})
		}
	}
	if len(ts) == 0 {
		if u := endpoints[endpointController].URL; u != "" {
			ts = append(ts, user.Transport{Kind: user.TransportNATS, URL: u})
		}
		if u := endpoints[endpointAdmin].URL; u != "" {
			ts = append(ts, user.Transport{Kind: user.TransportHTTPS, URL: u})
		}
	}
	adminURL := ""
	for _, t := range ts {
		if t.Kind == user.TransportHTTPS {
			adminURL = t.URL
			break
		}
	}
	return ts, adminURL
}

// addAgentTLS issues the agent's client certificate for hostname from the
// intermediate CA (extended key usage clientAuth alone: it does not serve
// TLS for the name) and sets the CA bundle it trusts: the intermediate's
// chain plus the CA the services trust.
func (adminServer *AdminServer) addAgentTLS(ac *user.AgentConfiguration, hostname string) error {
	if adminServer.intermediateCA == nil {
		return errNoIntermediateCA
	}
	cert, key, err := adminServer.intermediateCA.NewClientCertificate(hostname, []string{hostname})
	if err != nil {
		return err
	}
	// The leaf with its intermediate: a server that trusts only the root
	// verifies the chain, and the client sends a certificate only when it
	// chains to a CA the server names as acceptable.
	intermediatePEM, err := pki.ParseCertificateX509ToPEM(adminServer.intermediateCA.Certificate)
	if err != nil {
		return err
	}
	if len(cert) > 0 && cert[len(cert)-1] != '\n' {
		cert.Append(pki.Certificate("\n"))
	}
	cert.Append(intermediatePEM)
	ac.Certificate = cert
	ac.PrivateKey = key
	caChain, err := adminServer.intermediateCA.Chain()
	if err != nil {
		return err
	}
	// The agent verifies the controller's certificate with this bundle, so
	// it needs the CA the services trust as well as its own issuing chain.
	ac.CA = caChain
	if adminServer.ServerOptions != nil && len(adminServer.ServerOptions.CA) > 0 {
		if len(ac.CA) > 0 && ac.CA[len(ac.CA)-1] != '\n' {
			ac.CA.Append(pki.Certificate("\n"))
		}
		ac.CA.Append(pki.Certificate(adminServer.ServerOptions.CA))
	}
	return nil
}

var errNoIntermediateCA = errors.New("agent: configuration: no intermediate CA configured (admin_server.intermediate_{ca,cert,key}_file)")

// sessionConfiguration is the AgentConfiguration pairing and sign-in hand
// an agent: an expiring JWT, its seed, a certificate for certName, its
// transports and the secrets it is granted.
func (adminServer *AdminServer) sessionConfiguration(accountID string, agent *user.Agent, certName string) (*user.AgentConfiguration, error) {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return nil, err
	}
	token, expires, err := adminServer.issueAgentJWT(accountID, agent)
	if err != nil {
		return nil, err
	}
	ac := &user.AgentConfiguration{
		AccountID:     accountID,
		HostID:        agent.HostID,
		JWT:           token,
		Seed:          agent.Seed,
		ControllerURL: endpoints[endpointController].URL,
		Name:          agent.Name,
		Kind:          agent.Kind,
		JWTExpiresAt:  expires,
	}
	ac.Transports, ac.AdminURL = agentTransports(endpoints, agent.Kind)
	ac.Secrets = adminServer.grantedSecretNames(accountID, agent.PublicKey)
	if err := adminServer.addAgentTLS(ac, certName); err != nil {
		return nil, err
	}
	return ac, nil
}
