package admin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bboxsys/platform/user"
)

// Managed agents: docs/AGENT_PAIRING_AND_SECRETS.md.

// Agent kinds.
const (
	AgentKindKubernetes = "kubernetes"
	AgentKindHost       = "host"
)

// Lifetimes of the agent JWTs that pairing, sign-in and renewal issue.
// HostJWTLifetime is a variable for SetLifetimesForTest alone; a product
// never changes it.
const KubernetesJWTLifetime = 60 * time.Minute

var HostJWTLifetime = 24 * time.Hour

// MaxManagedConfigBytes is the largest product section of a managed agent.
const MaxManagedConfigBytes = 64 << 10

// SubjectAgentConfig prefixes the notice that an agent's product section
// changed, published empty in its account as agents.config.{publicKey}.
const SubjectAgentConfig = user.AgentConfigSubjectPrefix

// SignInVerifier checks a credential an agent presents to
// POST /api/v1/agents/signin and names the managed agent it belongs to. An
// error is a refusal, the same 401 whatever it says, unless it is
// ErrSignInUnavailable: that one is a 503.
type SignInVerifier interface {
	VerifySignIn(ctx context.Context, kind, credential string) (accountID, name string, err error)
}

// ApplyManagedAgent creates or updates a managed agent: its identity, its
// secret grants (managed; grants it no longer lists go), its product
// section and its NATS permissions. A name an unmanaged agent of the
// account has is ErrAgentNameTaken. When the section of an existing agent
// changes, its generation goes up by one and an empty message on
// agents.config.{publicKey} in its account tells the agent to read it
// again. An apply that changes nothing writes,
// logs and announces nothing, and still answers the state. Two managed
// agents never have the same SignIn: the second is refused.
func (adminServer *AdminServer) ApplyManagedAgent(m ManagedAgent) (ManagedAgentState, error) {
	return adminServer.applyManagedAgent(m, "")
}

// applyManagedAgent is ApplyManagedAgent for the service with the public key
// by, "" for the host's own call. A refused value is a *managedAgentRefused,
// an account that does not exist errNoAgentAccount.
func (adminServer *AdminServer) applyManagedAgent(m ManagedAgent, by string) (ManagedAgentState, error) {
	if err := validManagedAgent(m); err != nil {
		return ManagedAgentState{}, &managedAgentRefused{err}
	}
	config, err := normalizeManagedConfig(m.Config)
	if err != nil {
		return ManagedAgentState{}, &managedAgentRefused{err}
	}
	perms := clonePermissions(m.Permissions)
	if err := adminServer.accountForAgent(m); err != nil {
		return ManagedAgentState{}, err
	}
	secrets := slices.Clone(m.Secrets)
	slices.Sort(secrets)
	secrets = slices.Compact(secrets)

	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(m.AccountID, m.Name)
	configChanged := false
	// reissued: the agent's roles or permissions changed, so the JWT it
	// holds is not what the admin would issue now. The config notice tells
	// a connected agent to renew at once rather than at its next renewal.
	reissued := false
	// unchanged: the record stored is the one this apply would store, so
	// nothing is written, logged or announced.
	unchanged := false
	switch {
	case err == nil && agent.ManagedBy == "":
		return ManagedAgentState{}, ErrAgentNameTaken
	case err == nil:
		if m.SignIn != "" && m.SignIn != agent.SignIn {
			if err := adminServer.signInFree(m.AccountID, m.Name, m.SignIn); err != nil {
				return ManagedAgentState{}, err
			}
		}
		rolesChanged := !slices.Equal(agent.Roles, m.Roles)
		permsChanged := !samePermissions(agent.Permissions, perms)
		configChanged = !bytes.Equal(agent.ManagedConfig, config)
		unchanged = !rolesChanged && !permsChanged && !configChanged &&
			agent.ManagedBy == m.ManagedBy && agent.Kind == m.Kind && slices.Equal(agent.ManagedSecrets, secrets) &&
			agent.SignIn == m.SignIn
		agent.ManagedBy, agent.Kind, agent.ManagedSecrets, agent.SignIn = m.ManagedBy, m.Kind, secrets, m.SignIn
		agent.ManagedConfig = config
		if configChanged {
			agent.ManagedConfigGeneration++
		}
		if rolesChanged || permsChanged {
			reissued = true
			agent.Roles = slices.Clone(m.Roles)
			agent.Permissions = perms
			kp, err := adminServer.st.GetAccountKeyPair(m.AccountID)
			if err != nil {
				return ManagedAgentState{}, err
			}
			if err := agent.Reissue(kp); err != nil {
				return ManagedAgentState{}, err
			}
		}
	case errors.Is(err, errAgentNotFound):
		if m.SignIn != "" {
			if err := adminServer.signInFree(m.AccountID, m.Name, m.SignIn); err != nil {
				return ManagedAgentState{}, err
			}
		}
		kp, err := adminServer.st.GetAccountKeyPair(m.AccountID)
		if err != nil {
			return ManagedAgentState{}, err
		}
		agent, err = user.NewAgent(&user.UserConfig{
			AccountID:   m.AccountID,
			HostID:      adminServer.st.freeAgentKey(m.AccountID, m.Name),
			Roles:       slices.Clone(m.Roles),
			Permissions: perms,
		}, kp)
		if err != nil {
			return ManagedAgentState{}, err
		}
		agent.Name, agent.ManagedBy, agent.Kind, agent.ManagedSecrets = m.Name, m.ManagedBy, m.Kind, secrets
		agent.SignIn = m.SignIn
		agent.ManagedConfig = config
		if config != nil {
			agent.ManagedConfigGeneration = 1
		}
	default:
		return ManagedAgentState{}, err
	}
	if !unchanged {
		if err := adminServer.st.PutAgent(m.AccountID, agent); err != nil {
			return ManagedAgentState{}, err
		}
	}
	// The grants are compared one by one and written only where they differ.
	if err := adminServer.syncManagedGrants(m.AccountID, agent); err != nil {
		return ManagedAgentState{}, err
	}
	if unchanged {
		return adminServer.managedAgentState(m.AccountID, agent, adminServer.agentReports.get(m.AccountID, agent.PublicKey)), nil
	}
	if configChanged || reissued {
		adminServer.publishConfigNotice(m.AccountID, agent.PublicKey)
	}
	line := adminServer.Logger.InfoE().Str("accountID", m.AccountID).Str("agent", m.Name).Str("kind", m.Kind).Str("managedBy", m.ManagedBy).
		Int("secrets", len(secrets)).Bool("config", config != nil).Bool("permissions", perms != nil)
	if by != "" {
		line = line.Str("by", by)
	}
	line.Msg("managed agent applied")
	return adminServer.managedAgentState(m.AccountID, agent, adminServer.agentReports.get(m.AccountID, agent.PublicKey)), nil
}

// normalizeManagedConfig answers the section as it is stored: nil for
// none (empty or null), else the object as the store's encoder writes it:
// compacted, with <, >, &, U+2028 and U+2029 as escapes. An apply compared
// with other bytes than those stored would see a change each time. Anything
// but an object, or one larger than MaxManagedConfigBytes compacted, is an
// error that names no value.
func normalizeManagedConfig(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("managed agent: config is a JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, errors.New("managed agent: config is not valid JSON")
	}
	var b bytes.Buffer
	if err := json.Compact(&b, trimmed); err != nil {
		return nil, errors.New("managed agent: config is not valid JSON")
	}
	if b.Len() > MaxManagedConfigBytes {
		return nil, fmt.Errorf("managed agent: config is larger than %d KiB", MaxManagedConfigBytes>>10)
	}
	stored, err := json.Marshal(json.RawMessage(b.Bytes()))
	if err != nil {
		return nil, errors.New("managed agent: config is not valid JSON")
	}
	return stored, nil
}

// ConfigVersion is the version of a stored product section: the lowercase
// hex SHA-256 of its bytes, "" for none.
func ConfigVersion(config json.RawMessage) string {
	if len(config) == 0 {
		return ""
	}
	sum := sha256.Sum256(config)
	return hex.EncodeToString(sum[:])
}

// clonePermissions copies p; empty permissions are nil.
func clonePermissions(p *user.NATSPermissions) *user.NATSPermissions {
	if p.IsEmpty() {
		return nil
	}
	return &user.NATSPermissions{
		PublishAllow:   slices.Clone(p.PublishAllow),
		PublishDeny:    slices.Clone(p.PublishDeny),
		SubscribeAllow: slices.Clone(p.SubscribeAllow),
		SubscribeDeny:  slices.Clone(p.SubscribeDeny),
	}
}

func samePermissions(a, b *user.NATSPermissions) bool {
	if a.IsEmpty() || b.IsEmpty() {
		return a.IsEmpty() == b.IsEmpty()
	}
	return slices.Equal(a.PublishAllow, b.PublishAllow) && slices.Equal(a.PublishDeny, b.PublishDeny) &&
		slices.Equal(a.SubscribeAllow, b.SubscribeAllow) && slices.Equal(a.SubscribeDeny, b.SubscribeDeny)
}

func validManagedAgent(m ManagedAgent) error {
	switch {
	case m.AccountID == "":
		return errors.New("managed agent: account_id is required")
	case !ValidName(m.Name):
		return ErrAgentNameInvalid
	case m.ManagedBy == "":
		return errors.New("managed agent: managed_by is required")
	case m.Kind != AgentKindKubernetes && m.Kind != AgentKindHost:
		return errors.New("managed agent: kind is kubernetes or host")
	}
	if err := validateRoles(m.Roles); err != nil {
		return err
	}
	if err := validSignIn(m.Kind, m.SignIn); err != nil {
		return err
	}
	for _, s := range m.Secrets {
		if !ValidName(s) {
			return fmt.Errorf("managed agent: secret %q is not a DNS label", s)
		}
	}
	return nil
}

// DeleteManagedAgent deletes a managed agent, its identity, its grants and
// its pairing tokens. Deleting one that does not exist is not an error;
// an agent the console or a pairing created is ErrAgentNotManaged. Its
// gateway grant is the host's to remove (gateway.Server.DeleteManagedGrant).
func (adminServer *AdminServer) DeleteManagedAgent(accountID, name string) error {
	_, err := adminServer.deleteManagedAgent(accountID, name, 0, "")
	return err
}

// DeleteManagedAgentAt is DeleteManagedAgent for a host that counts the
// generations of its definitions, and keeps that the agent was removed at
// this one (ManagedAgentRemovals), also of an agent that is not there: one
// that was removed before it was ever applied. generation is above 0. In an
// account that does not exist nothing is kept.
func (adminServer *AdminServer) DeleteManagedAgentAt(accountID, name string, generation int64) error {
	if generation <= 0 {
		return errRemovalGeneration
	}
	_, err := adminServer.deleteManagedAgent(accountID, name, generation, "")
	return err
}

// deleteManagedAgent is DeleteManagedAgent, or with a generation
// DeleteManagedAgentAt, for the service with the public key by, "" for the
// host's own call; deleted is false when there was none.
func (adminServer *AdminServer) deleteManagedAgent(accountID, name string, generation int64, by string) (deleted bool, err error) {
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByName(accountID, name)
	gone := errors.Is(err, errAgentNotFound)
	if err != nil && !gone {
		return false, err
	}
	if !gone && agent.ManagedBy == "" {
		return false, ErrAgentNotManaged
	}
	kept := false
	if generation > 0 {
		// Before the agent: a delete cut short after it is made again, and
		// until then the agent is in the list.
		if kept, err = adminServer.keepRemoval(accountID, name, generation); err != nil {
			return false, err
		}
	}
	if gone {
		if kept {
			line := adminServer.Logger.InfoE().Str("accountID", accountID).Str("agent", name).Int64("generation", generation)
			if by != "" {
				line = line.Str("by", by)
			}
			line.Msg("managed agent removal kept")
		}
		return false, nil
	}
	if err := adminServer.deleteAgentData(accountID, agent); err != nil {
		return false, err
	}
	line := adminServer.Logger.InfoE().Str("accountID", accountID).Str("agent", name).Str("managedBy", agent.ManagedBy)
	if by != "" {
		line = line.Str("by", by)
	}
	line.Msg("managed agent deleted")
	return true, nil
}

// deleteAgentData deletes an agent's identity, its secret grants, its
// pairing tokens, its last-seen record and its last report, and revokes its
// JWTs on NATS.
func (adminServer *AdminServer) deleteAgentData(accountID string, agent *user.Agent) error {
	if err := adminServer.st.DeleteAgent(accountID, agent.HostID); err != nil {
		return err
	}
	adminServer.identityDeleted(accountID, IdentityKindAgent, agent.PublicKey)
	if err := adminServer.deleteGrantsOf(accountID, agent.PublicKey); err != nil {
		return err
	}
	if agent.Name != "" {
		if err := adminServer.deletePairingTokensFor(accountID, agent.Name); err != nil {
			return err
		}
	}
	_ = adminServer.st.DeleteScoped(accountID, lastSeenPrefix, agent.PublicKey)
	adminServer.agentReports.drop(accountID, agent.PublicKey)
	return nil
}

// managedRemovalPrefix scopes the removals of managed agents:
// {account}:managedagentremoval:{name}, a ManagedAgentRemoval. They go with
// their account.
const managedRemovalPrefix = "managedagentremoval"

// errRemovalGeneration refuses a removal without the generation it is of.
var errRemovalGeneration = errors.New("managed agent: the generation of a removal is above 0")

// keepRemoval keeps that an agent was removed at generation; written is false
// when one as high is kept already, or the account does not exist. The caller
// holds agentNames.
func (adminServer *AdminServer) keepRemoval(accountID, name string, generation int64) (written bool, err error) {
	if !ValidName(name) {
		return false, ErrAgentNameInvalid
	}
	switch _, err := adminServer.st.GetAccountByID(accountID); {
	case notOnRecord(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("managed agent %s: the account could not be read: %w", name, err)
	}
	var kept ManagedAgentRemoval
	err = adminServer.st.GetScoped(accountID, managedRemovalPrefix, name, &kept)
	if err != nil && !notOnRecord(err) {
		return false, fmt.Errorf("managed agent %s: its last removal could not be read: %w", name, err)
	}
	if err == nil && kept.Generation >= generation {
		return false, nil
	}
	return true, adminServer.st.PutScoped(accountID, managedRemovalPrefix, name,
		ManagedAgentRemoval{AccountID: accountID, Name: name, Generation: generation, RemovedAt: time.Now().UTC()})
}

// ManagedAgentRemovals lists the removals kept (DeleteManagedAgentAt), of
// every account, by account and name: all of them or an error. An agent may
// have the name again since.
func (adminServer *AdminServer) ManagedAgentRemovals() ([]ManagedAgentRemoval, error) {
	var accounts []string
	unread, err := eachSealed(adminServer.st, accountKeyPrefix, func(a *user.Account) { accounts = append(accounts, a.ID) })
	if err != nil {
		return nil, err
	}
	out := []ManagedAgentRemoval{}
	for _, id := range accounts {
		prefix, err := scopedRecordPrefix(id, managedRemovalPrefix)
		if err != nil {
			return nil, err
		}
		n, err := eachSealed(adminServer.st, prefix, func(r *ManagedAgentRemoval) { out = append(out, *r) })
		if err != nil {
			return nil, err
		}
		unread += n
	}
	if unread > 0 {
		return nil, fmt.Errorf("%d records could not be read", unread)
	}
	slices.SortFunc(out, func(a, b ManagedAgentRemoval) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

// ManagedAgentStates lists every managed agent of every account.
func (adminServer *AdminServer) ManagedAgentStates() ([]ManagedAgentState, error) {
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		return nil, err
	}
	out := []ManagedAgentState{}
	for _, a := range *accounts {
		states, err := adminServer.managedAgentStatesOf(a.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, states...)
	}
	return out, nil
}

func (adminServer *AdminServer) managedAgentStatesOf(accountID string) ([]ManagedAgentState, error) {
	reports := adminServer.agentReports.ofAccount(accountID) // before the records
	agents, err := adminServer.st.GetAgents(accountID)
	if err != nil {
		return nil, err
	}
	out := []ManagedAgentState{}
	for i := range *agents {
		if a := &(*agents)[i]; a.ManagedBy != "" {
			out = append(out, adminServer.managedAgentState(accountID, a, reportOf(reports, a.PublicKey)))
		}
	}
	return out, nil
}

// managedAgentState is the agent of the record a with its last report. The
// caller has read the report before the record, or both under agentNames: the
// time of the first report is in the record before the report is kept
// (PostMyStatus), so the state has both or no report.
func (adminServer *AdminServer) managedAgentState(accountID string, a *user.Agent, report *AgentReport) ManagedAgentState {
	st := ManagedAgentState{
		ManagedAgent: ManagedAgent{
			AccountID:   accountID,
			Name:        a.Name,
			ManagedBy:   a.ManagedBy,
			Kind:        a.Kind,
			Roles:       a.Roles,
			Secrets:     a.ManagedSecrets,
			Config:      a.ManagedConfig,
			Permissions: clonePermissions(a.Permissions),
			SignIn:      a.SignIn,
		},
		PublicKey:        a.PublicKey,
		ConfigVersion:    ConfigVersion(a.ManagedConfig),
		ConfigGeneration: a.ManagedConfigGeneration,
		Paired:           !a.PairedAt.IsZero(),
		LastSeen:         adminServer.st.agentLastSeen(accountID, a.PublicKey),
		Report:           report,
		FirstReportAt:    a.FirstReportAt,
	}
	for _, name := range a.ManagedSecrets {
		if _, err := adminServer.getSecret(accountID, name); err != nil {
			st.MissingSecrets = append(st.MissingSecrets, name)
		}
	}
	return st
}

// SetSignInVerifier sets the verifier of POST /api/v1/agents/signin.
// Without one every sign-in is refused.
func (adminServer *AdminServer) SetSignInVerifier(v SignInVerifier) {
	adminServer.signInMu.Lock()
	defer adminServer.signInMu.Unlock()
	adminServer.signIn = v
}

func (adminServer *AdminServer) signInVerifier() SignInVerifier {
	adminServer.signInMu.RLock()
	defer adminServer.signInMu.RUnlock()
	return adminServer.signIn
}

// GetManagedAgents serves GET /api/v1/managed-agents: the managed agents
// of the caller's account, of every account for a super administrator, or
// of the one ?account_id= names. A holder of agents.manage gets every
// account's, whole (listEveryManagedAgent). ?sections=false leaves the
// sections out.
func (adminServer *AdminServer) GetManagedAgents(w http.ResponseWriter, r *http.Request) {
	holder, err := adminServer.auth.HasCapability(r, CapabilityAgentsManage)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("managed agents: the capabilities could not be read")
		writeCapabilityUnavailable(w)
		return
	}
	c := adminServer.callerOf(r)
	if !holder && !c.manages(c.Account) {
		writeErrorJSON(w, http.StatusForbidden, "an account administrator is required")
		return
	}
	sections, ok := sectionsAsked(w, r)
	if !ok {
		return
	}
	if holder {
		adminServer.listEveryManagedAgent(w, r, sections)
		return
	}
	var states []ManagedAgentState
	if account := r.URL.Query().Get("account_id"); c.Super && account != "" {
		states, err = adminServer.managedAgentStatesOf(account)
	} else if c.Super {
		states, err = adminServer.ManagedAgentStates()
	} else {
		states, err = adminServer.managedAgentStatesOf(c.Account)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("managed agents: list failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the managed agents could not be read")
		return
	}
	if !sections {
		withoutSections(states)
	}
	writeList(w, r, states, managedAgentOrder)
}

// refuseManagedAgent answers 409 for a managed agent and reports whether
// it did.
func refuseManagedAgent(w http.ResponseWriter, a *user.Agent) bool {
	if a == nil || a.ManagedBy == "" {
		return false
	}
	writeErrorJSON(w, http.StatusConflict, "managed by "+a.ManagedBy)
	return true
}

// publishConfigNotice publishes agents.config.{publicKey} in the agent's
// account on the account's collector connection. Without one the notice is
// skipped: an agent over NATS reads the section again at its next
// connection, one over HTTPS at its next poll.
func (adminServer *AdminServer) publishConfigNotice(accountID, publicKey string) {
	var nc interface {
		Publish(string, []byte) error
	}
	if col := adminServer.collectors; col != nil {
		if c := col.Conn(accountID); c != nil {
			nc = c
		}
	}
	if nc == nil {
		adminServer.Logger.InfoE().Str("accountID", accountID).Str("publicKey", publicKey).Msg("managed agent: no connection in the account; config notice skipped")
		return
	}
	if err := nc.Publish(SubjectAgentConfig+publicKey, nil); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Str("publicKey", publicKey).Msg("managed agent: config notice failed")
	}
}

// AgentConfigResponse is the answer of GET /api/v1/agents/me/config.
type AgentConfigResponse struct {
	// Config is the product section, null when there is none.
	Config json.RawMessage `json:"config"`
	// Version is its version (ConfigVersion), "" when there is none.
	Version string `json:"version"`
	// Generation counts the changes of the managed agent's section, the
	// removal of one included. It is 0 for any other identity, for an agent
	// that never had a section, and for a section stored before v0.65.0
	// until it changes.
	Generation int64 `json:"generation"`
	// AccessVersion is the version of the roles and NATS permissions the
	// JWT issued to the agent now would carry (user.AccessVersion). An agent
	// whose JWT is of another one renews it: that is how an agent that was
	// away when they changed learns of it. It is absent for a user and a
	// service, which do not renew here.
	AccessVersion string `json:"access_version,omitempty"`
}

// GetMyConfig serves GET /api/v1/agents/me/config: the caller's product
// section, its version and its generation, and for an agent the version of
// its access. Only a managed agent has a section; any other identity on
// record gets {"config": null, "version": "", "generation": 0}.
func (adminServer *AdminServer) GetMyConfig(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if !c.onRecord() {
		writeErrorJSON(w, http.StatusUnauthorized, "the identity is not on record")
		return
	}
	ans := AgentConfigResponse{Config: json.RawMessage("null")}
	if c.agent != nil {
		adminServer.st.touchAgent(c.Account, c.PublicKey)
		ans.AccessVersion = agentAccessVersion(c.agent)
		if c.agent.ManagedBy != "" {
			ans.Generation = c.agent.ManagedConfigGeneration
			if len(c.agent.ManagedConfig) > 0 {
				ans.Config, ans.Version = c.agent.ManagedConfig, ConfigVersion(c.agent.ManagedConfig)
			}
		}
	}
	// The section goes out byte for byte as it is stored: the version is the
	// hash of those bytes, and the agent checks it. An encoder could write
	// them otherwise.
	rest, err := json.Marshal(struct {
		Version       string `json:"version"`
		Generation    int64  `json:"generation"`
		AccessVersion string `json:"access_version,omitempty"`
	}{ans.Version, ans.Generation, ans.AccessVersion})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the section could not be read")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(slices.Concat([]byte(`{"config":`), ans.Config, []byte(","), rest[1:], []byte("\n")))
}
