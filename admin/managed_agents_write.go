package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// The managed agents for a service in another process, the holder of
// agents.manage (docs/INSTALLATION.md): ApplyManagedAgent,
// DeleteManagedAgent, DeleteManagedAgentAt, ManagedAgentStates and
// ManagedAgentRemovals as routes. An answer holds the
// agent as it is stored and its public key, never its seed or a JWT.

const (
	// maxManagedAgentBody bounds the body of PUT
	// /api/v1/managed-agents/{account}/{name}: a section of
	// MaxManagedConfigBytes and as much again.
	maxManagedAgentBody = 128 << 10
	// maxSignInSubject bounds ManagedAgent.SignIn.
	maxSignInSubject = 512
)

// errNoAgentAccount is wrapped by ApplyManagedAgent for an account that does
// not exist.
var errNoAgentAccount = errors.New("no such account")

// managedAgentRefused is the error of a managed agent whose values are
// refused: another try with the same ones ends the same.
type managedAgentRefused struct{ err error }

func (e *managedAgentRefused) Error() string { return e.err.Error() }
func (e *managedAgentRefused) Unwrap() error { return e.err }

// PutManagedAgent serves PUT /api/v1/managed-agents/{account}/{name} for the
// holders of agents.manage: ApplyManagedAgent. The accounts the platform
// keeps for itself (NATS's own and the nodes') take no agent here.
func (adminServer *AdminServer) PutManagedAgent(w http.ResponseWriter, r *http.Request) {
	account, name := mux.Vars(r)["account"], mux.Vars(r)["name"]
	var m ManagedAgent
	if !decodeJSONBody(w, r, maxManagedAgentBody, &m) {
		return
	}
	if (m.AccountID != "" && m.AccountID != account) || (m.Name != "" && m.Name != name) {
		writeErrorJSON(w, http.StatusBadRequest, "account_id and name are those of the path")
		return
	}
	m.AccountID, m.Name = account, name
	m.Config = unescapeSection(m.Config)
	c := adminServer.callerOf(r)
	if a, err := adminServer.st.GetAccountByID(account); err == nil && (a.Name == systemAccountName || a.Name == NodesAccountName) {
		adminServer.logManagedRefusal(c, account, name, errors.New("the platform's own accounts take no agent"))
		writeErrorJSON(w, http.StatusBadRequest, "this account takes no agent")
		return
	}
	state, err := adminServer.applyManagedAgent(m, c.PublicKey)
	var refused *managedAgentRefused
	switch {
	case err == nil:
		writeJSONBody(w, http.StatusOK, state)
	case errors.As(err, &refused):
		adminServer.logManagedRefusal(c, account, name, err)
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errNoAgentAccount):
		writeErrorJSON(w, http.StatusNotFound, "no such account")
	case errors.Is(err, ErrAgentNameTaken):
		adminServer.logManagedRefusal(c, account, name, err)
		writeErrorJSON(w, http.StatusConflict, "an agent that is not managed has the name")
	default:
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("agent", name).Msg("managed agent: apply failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the agent could not be stored")
	}
}

// sectionEscapes are what json.Marshal writes for the characters it does not
// leave as they are inside a json.RawMessage.
var sectionEscapes = map[string]string{`\u003c`: "<", `\u003e`: ">", `\u0026`: "&", `\u2028`: "\u2028", `\u2029`: "\u2029"}

// unescapeSection takes back the escapes a client's encoder put into a
// section on its way: its size is measured as the host's own call would
// have it, and what is stored is the same either way.
func unescapeSection(raw json.RawMessage) json.RawMessage {
	if !bytes.Contains(raw, []byte(`\u`)) {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '\\' || i+1 == len(raw) {
			out = append(out, raw[i])
			i++
			continue
		}
		if i+6 <= len(raw) {
			if c, ok := sectionEscapes[string(raw[i:i+6])]; ok {
				out = append(out, c...)
				i += 6
				continue
			}
		}
		// Another escape: both bytes, so that a backslash of the text itself
		// (\\) never begins one.
		out = append(out, raw[i], raw[i+1])
		i += 2
	}
	return out
}

// logManagedRefusal says why a write was refused, once per request: the
// caller is told a status, and its own log names no more than that.
func (adminServer *AdminServer) logManagedRefusal(c idCaller, account, name string, err error) {
	adminServer.Logger.WarnE().Err(err).Str("accountID", account).Str("agent", name).Str("by", c.PublicKey).Msg("managed agent refused")
}

// managedAgentDeleted is the answer of DELETE
// /api/v1/managed-agents/{account}/{name}.
type managedAgentDeleted struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

// RemoveManagedAgent serves DELETE /api/v1/managed-agents/{account}/{name}
// for the holders of agents.manage: DeleteManagedAgent, or with ?generation=
// DeleteManagedAgentAt.
func (adminServer *AdminServer) RemoveManagedAgent(w http.ResponseWriter, r *http.Request) {
	account, name := mux.Vars(r)["account"], mux.Vars(r)["name"]
	generation := int64(0)
	if q := r.URL.Query(); q.Has("generation") {
		n, err := strconv.ParseInt(q.Get("generation"), 10, 64)
		if err != nil || n <= 0 {
			writeErrorJSON(w, http.StatusBadRequest, "generation is a whole number above 0")
			return
		}
		generation = n
	}
	deleted, err := false, error(nil)
	if !strings.Contains(account, ":") { // one with a colon is no account
		deleted, err = adminServer.deleteManagedAgent(account, name, generation, adminServer.callerOf(r).PublicKey)
	}
	switch {
	case err == nil:
		writeJSONBody(w, http.StatusOK, managedAgentDeleted{Name: name, Deleted: deleted})
	case errors.Is(err, ErrAgentNameInvalid):
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrAgentNotManaged):
		writeErrorJSON(w, http.StatusConflict, "the agent is not managed")
	default:
		adminServer.Logger.ErrorE().Err(err).Str("accountID", account).Str("agent", name).Msg("managed agent: delete failed")
		writeErrorJSON(w, http.StatusInternalServerError, "the agent could not be deleted")
	}
}

// GetManagedAgentRemovals serves GET /api/v1/managed-agents/removals for the
// holders of agents.manage: ManagedAgentRemovals, whole.
func (adminServer *AdminServer) GetManagedAgentRemovals(w http.ResponseWriter, _ *http.Request) {
	removals, err := adminServer.ManagedAgentRemovals()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("managed agents: the removals could not be read")
		writeErrorJSON(w, http.StatusInternalServerError, "the removals could not be read")
		return
	}
	writeJSONBody(w, http.StatusOK, removals)
}

// listEveryManagedAgent answers GET /api/v1/managed-agents for a holder of
// agents.manage: every managed agent of every account, or an error. Who
// asks compares the list with its own and deletes, so there is no page and
// no filter, and a record that does not open fails the whole.
func (adminServer *AdminServer) listEveryManagedAgent(w http.ResponseWriter, r *http.Request, sections bool) {
	q := r.URL.Query()
	for _, part := range []string{"limit", "offset", "account_id"} {
		if q.Has(part) {
			writeErrorJSON(w, http.StatusBadRequest, "this list is answered whole: no "+part)
			return
		}
	}
	states, err := adminServer.wholeManagedAgentStates()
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

func managedAgentOrder(a, b ManagedAgentState) bool {
	if a.AccountID != b.AccountID {
		return a.AccountID < b.AccountID
	}
	return a.Name < b.Name
}

// withoutSections takes the sections out of the list. Their versions and
// generations stay.
func withoutSections(states []ManagedAgentState) {
	for i := range states {
		states[i].Config = nil
	}
}

// sectionsAsked reads ?sections= of the list: true unless it is "false". It
// answers 400 itself for another word.
func sectionsAsked(w http.ResponseWriter, r *http.Request) (sections, ok bool) {
	switch r.URL.Query().Get("sections") {
	case "", "true":
		return true, true
	case "false":
		return false, true
	}
	writeErrorJSON(w, http.StatusBadRequest, "sections is true or false")
	return false, false
}

// eachSealed calls fn with every record under prefix, its sealed fields
// opened, and answers how many did not open or decode: what listSealed
// passes over without a word to its caller.
func eachSealed[T any](s *Store, prefix string, fn func(*T)) (unread int, err error) {
	err = s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, value []byte) error {
			opened, err := s.openRecord(key, value)
			if err != nil {
				unread++
				return nil
			}
			var v T
			if err := json.Unmarshal(opened, &v); err != nil {
				unread++
				return nil
			}
			fn(&v)
			return nil
		})
	})
	return unread, err
}

// eachAgent calls fn with every agent of every account and answers how many
// records, an account's or an agent's, could not be read.
func (s *Store) eachAgent(fn func(accountID string, a *user.Agent)) (unread int, err error) {
	var accounts []string
	unread, err = eachSealed(s, accountKeyPrefix, func(a *user.Account) { accounts = append(accounts, a.ID) })
	if err != nil {
		return unread, err
	}
	for _, id := range accounts {
		prefix, err := scopedRecordPrefix(id, "agent")
		if err != nil {
			return unread, err
		}
		n, err := eachSealed(s, prefix, func(a *user.Agent) { fn(id, a) })
		unread += n
		if err != nil {
			return unread, err
		}
	}
	return unread, nil
}

// wholeManagedAgentStates is ManagedAgentStates that fails when a record
// could not be read, where that one leaves it out.
func (adminServer *AdminServer) wholeManagedAgentStates() ([]ManagedAgentState, error) {
	type managed struct {
		account string
		agent   *user.Agent
	}
	var agents []managed
	reports := adminServer.agentReports.all() // before the records
	unread, err := adminServer.st.eachAgent(func(accountID string, a *user.Agent) {
		if a.ManagedBy != "" {
			agents = append(agents, managed{accountID, a})
		}
	})
	if err != nil {
		return nil, err
	}
	if unread > 0 {
		return nil, fmt.Errorf("%d records could not be read", unread)
	}
	out := make([]ManagedAgentState, 0, len(agents))
	for _, m := range agents {
		out = append(out, adminServer.managedAgentState(m.account, m.agent, reportOf(reports[m.account], m.agent.PublicKey)))
	}
	return out, nil
}

// validSignIn checks ManagedAgent.SignIn: only an agent of kind kubernetes
// has one, of printable characters without a space.
func validSignIn(kind, subject string) error {
	switch {
	case subject == "":
		return nil
	case kind != AgentKindKubernetes:
		return errors.New("managed agent: sign_in is for an agent of kind kubernetes")
	case len(subject) > maxSignInSubject, strings.ContainsFunc(subject, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }):
		return errors.New("managed agent: sign_in is not valid")
	}
	return nil
}

// signInFree refuses a subject another managed agent signs in as. The
// caller holds agentNames, which every write of an agent holds.
func (adminServer *AdminServer) signInFree(accountID, name, subject string) error {
	taken := false
	_, err := adminServer.st.eachAgent(func(account string, a *user.Agent) {
		if a.ManagedBy != "" && a.SignIn == subject && (account != accountID || a.Name != name) {
			taken = true
		}
	})
	if err != nil {
		return err
	}
	if taken {
		return &managedAgentRefused{errors.New("managed agent: another managed agent has the sign_in")}
	}
	return nil
}

// AgentBySignIn is the managed agent whose SignIn is subject. known is
// false while some managed kubernetes agent was stored without one, or a
// record could not be read: whose an unmatched subject is cannot be said
// then, and the verifier answers ErrSignInUnavailable and no refusal. An
// error is no answer either: the agents could not be read, no subject was
// given, or two agents have it.
func (adminServer *AdminServer) AgentBySignIn(subject string) (accountID, name string, known bool, err error) {
	if subject == "" {
		return "", "", false, errors.New("agent by sign-in: no subject")
	}
	type agentName struct{ account, name string }
	var found []agentName
	without := 0
	unread, err := adminServer.st.eachAgent(func(account string, a *user.Agent) {
		switch {
		case a.ManagedBy == "" || a.Kind != AgentKindKubernetes:
		case a.SignIn == "":
			without++
		case a.SignIn == subject:
			found = append(found, agentName{account, a.Name})
		}
	})
	switch {
	case err != nil:
		return "", "", false, fmt.Errorf("agent by sign-in: %w", err)
	case len(found) > 1:
		return "", "", false, errors.New("agent by sign-in: more than one managed agent has the subject")
	case len(found) == 1:
		return found[0].account, found[0].name, true, nil
	}
	return "", "", unread == 0 && without == 0, nil
}

// accountForAgent finds the account of a managed agent. One that does not
// exist is errNoAgentAccount.
func (adminServer *AdminServer) accountForAgent(m ManagedAgent) error {
	a, err := adminServer.st.GetAccountByID(m.AccountID)
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
		return fmt.Errorf("managed agent %s: the account could not be read: %w", m.Name, err)
	}
	if err != nil || a.ID == "" {
		return fmt.Errorf("managed agent %s: %w", m.Name, errNoAgentAccount)
	}
	if adminServer.st.isHostAccount(a.ID) {
		return &managedAgentRefused{ErrHostAccount}
	}
	return nil
}

// writeCapabilityUnavailable answers a request whose caller's capabilities
// cannot be told now.
func writeCapabilityUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", client.UnavailableRetryAfter)
	http.Error(w, client.UnavailableBody, http.StatusServiceUnavailable)
}
