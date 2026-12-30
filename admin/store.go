package admin

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/nats-io/nkeys"
)

type Store struct {
	*store.Store
	secrets *secretBox
	// log writes the start pass's line and the reads of sealed values
	// that do not open. NewAdminServer replaces it with the server's.
	log *logger.Logger
	// agentNames serializes the writes that keep agent names unique in
	// an account.
	agentNames sync.Mutex
	// users orders every write of a user record (PutUser, UpdateUser,
	// DeleteUser): a write never puts back what another one changed in
	// between, TokensValidAfter above all. A token that rests on a session or
	// a sign-in is signed under its read half (AdminServer.signServiceBearer,
	// signSession, signOwnCredentials), and a revocation takes its time under
	// the lock (revokeUserSessions): a token is either signed first, and dated
	// no later than the revocation, or sees it.
	users sync.RWMutex
	// processes are the service identities the host named, with what each
	// may do (capabilities.go). In memory alone: nothing of it is ever
	// written.
	processes atomic.Pointer[processSet]
	// namedBefore reports whether the host named an identity at an earlier
	// start (AdminServer.namedBefore), set once before the store is shared;
	// nil for a store of its own.
	namedBefore func(publicKey string) bool
	// namedAny reports whether it named any (AdminServer.namedAny), set
	// beside it.
	namedAny func() bool
}

type AdminStoreOptions struct {
	Location    string `json:"location"`
	Application string `json:"application"`
	Component   string `json:"component"`
	// SecretsKey is the 32-byte AES key that seals the store's seeds and
	// secrets. When nil, the key is read from SecretsKeyFile, which defaults
	// to secrets.key beside the store directory. The file is generated only
	// for a store that holds no sealed value; otherwise a missing file fails
	// NewStore.
	SecretsKey     []byte `json:"-"`
	SecretsKeyFile string `json:"secrets_key_file"`
	// Logger writes the line of the start pass; nil is a logger of
	// Application and Component.
	Logger *logger.Logger `json:"-"`
}

// Secondary index types for cross-account lookups

// UserEmailIndex maps email to account and user ID for login lookups
type UserEmailIndex struct {
	AccountID string `json:"account_id"`
	UserID    string `json:"user_id"`
}

// OAuthIndex maps OAuth provider:subject to account ID
type OAuthIndex struct {
	AccountID string `json:"account_id"`
	UserID    string `json:"user_id"`
}

// InvitationIndex maps invitation token to account ID
type InvitationIndex struct {
	AccountID string `json:"account_id"`
}

// OIDCSlugIndex maps a per-tenant OIDC login slug to its account ID.
type OIDCSlugIndex struct {
	AccountID string `json:"account_id"`
}

// NewStore opens the admin store and its seal. A store without the
// seal_version marker is sealed at rest first (sealAtRest), before anything
// else can read it; a store with it must open with the key.
func NewStore(options *AdminStoreOptions) (*Store, error) {
	// Each commit is synced to disk: identities, grants and the vault must
	// survive the machine stopping, not only the process.
	s, err := store.NewStore(&store.Options{
		Location:    options.Location,
		Application: options.Application,
		Component:   options.Component,
		SyncWrites:  true,
	})
	if err != nil {
		return &Store{}, err
	}
	fail := func(err error) (*Store, error) {
		_ = s.Close()
		return &Store{}, err
	}
	st := &Store{Store: s, log: options.Logger}
	if st.log == nil {
		st.log = logger.NewLogger(options.Application, options.Component)
	}
	state, err := st.readSealState()
	if err != nil {
		return fail(err)
	}
	key := options.SecretsKey
	if key == nil {
		path := options.SecretsKeyFile
		if path == "" {
			path = defaultSecretsKeyPath(options.Location)
		}
		key, err = readSecretsKeyFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist) && (state.version > 0 || state.sealed):
			return fail(errSealNoKey)
		case errors.Is(err, os.ErrNotExist):
			key, err = createSecretsKey(path)
		}
		if err != nil {
			return fail(fmt.Errorf("secrets key: %w", err))
		}
	}
	box, err := newSecretBox(key)
	if err != nil {
		return fail(err)
	}
	st.secrets = box
	if state.version > 0 {
		err = st.checkSealedStore(state.version)
	} else {
		err = st.sealAtRest()
	}
	if err != nil {
		return fail(err)
	}
	return st, nil
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Initialization
// ///////////////////////////////////////////////////////////////////////////////////////
func (s *Store) PutInitialized() error {
	return s.PutOneRaw("initialized", "true")
}
func (s *Store) GetInitialized() (bool, error) {
	return s.GetKeyExists("initialized")
}
func (s *Store) PutInitializerData(initializerData InitializerData) error {
	return s.PutOne("initializer_data", initializerData)
}
func (s *Store) GetInitializerData() (InitializerData, error) {
	var initializerData InitializerData
	err := s.GetOne("initializer_data", &initializerData)
	return initializerData, err
}

// ///////////////////////////////////////////////////////////////////////////////////////
// User (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////
func (s *Store) NewUser(userConfig *user.UserConfig) (*user.User, error) {
	if s.isHostAccount(userConfig.AccountID) {
		return &user.User{}, ErrHostAccount
	}
	signingKeyPair, err := s.GetAccountKeyPair(userConfig.AccountID)
	if err != nil {
		return &user.User{}, err
	}
	// Email is the global login identifier and is resolved through a single
	// global index (user_email_index:{email}); the same email in two accounts
	// would clobber that index and misroute or lock out login. Enforce global
	// email uniqueness at creation time.
	if userConfig.Email != "" {
		if existing, _, lookupErr := s.GetUserByEmail(userConfig.Email); lookupErr == nil && existing != nil {
			return &user.User{}, fmt.Errorf("a user with email %s already exists", userConfig.Email)
		}
	}
	u, userPassword, err := user.NewUser(userConfig, signingKeyPair)
	if err != nil {
		return &user.User{}, err
	}
	err = s.PutUser(userConfig.AccountID, u)
	if err != nil {
		return &user.User{}, err
	}
	err = s.PutUserPassword(userConfig.AccountID, userPassword)
	if err != nil {
		return &user.User{}, err
	}
	return u, nil
}

// ErrUserNotFound is UpdateUser's answer for a user with no record.
var ErrUserNotFound = errors.New("admin: user not found")

// PutUser stores a user with account scoping and maintains the email index.
// The stored TokensValidAfter never moves back: when the record holds a
// later one than u, u takes it before the write. A change to a user that
// exists goes through UpdateUser, which reads and writes under one lock.
func (s *Store) PutUser(accountID string, u *user.User) error {
	s.users.Lock()
	defer s.users.Unlock()
	var stored user.User
	if err := s.GetScoped(accountID, "user", u.ID, &stored); err == nil && stored.TokensValidAfter > u.TokensValidAfter {
		u.TokensValidAfter = stored.TokensValidAfter
	}
	return s.putUserLocked(accountID, u)
}

// UpdateUser reads the user's record, applies change to it and writes it,
// all under the lock every user write takes, so no write in between is lost
// and a user deleted in between is not written back. It answers the
// written user, or ErrUserNotFound when there is no record. An error from
// change writes nothing and is returned.
func (s *Store) UpdateUser(accountID, userID string, change func(*user.User) error) (*user.User, error) {
	s.users.Lock()
	defer s.users.Unlock()
	var u user.User
	key, err := scopedRecordKey(accountID, "user", userID)
	if err != nil {
		return nil, ErrUserNotFound
	}
	if err := s.getSealed(key, &u); err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
		return nil, err
	} else if err != nil || u.ID == "" || u.ID != userID {
		return nil, ErrUserNotFound
	}
	notBefore := u.TokensValidAfter
	if err := change(&u); err != nil {
		return nil, err
	}
	u.TokensValidAfter = max(u.TokensValidAfter, notBefore)
	if err := s.putUserLocked(accountID, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// putUserLocked writes the user and its e-mail index. The caller holds
// s.users.
func (s *Store) putUserLocked(accountID string, u *user.User) error {
	// Store user in account scope: {accountID}:user:{userID}, its seed
	// and token sealed.
	key, err := scopedRecordKey(accountID, "user", u.ID)
	if err != nil {
		return err
	}
	if err := s.putSealed(key, u); err != nil {
		return err
	}
	// Maintain email index for cross-account login lookup
	index := &UserEmailIndex{AccountID: accountID, UserID: u.ID}
	return s.PutOne(fmt.Sprintf("user_email_index:%s", u.Email), index)
}

// GetUsers returns all users for an account
func (s *Store) GetUsers(accountID string) (*[]user.User, error) {
	users := make([]user.User, 0)
	err := listScopedSealed(s, accountID, "user", &users)
	return &users, err
}

// GetUsersStream streams users for an account
func (s *Store) GetUsersStream(w io.Writer, wg *sync.WaitGroup, accountID string) {
	s.GetScopedStreamProjected(w, wg, accountID, &store.Query{
		Prefix: "user",
	}, stripFields("seed", "token"))
}

// GetUserByEmail looks up a user by email using the global index
// Returns the user, their accountID, and any error
func (s *Store) GetUserByEmail(email string) (*user.User, string, error) {
	// Look up email index to find account
	var index UserEmailIndex
	err := s.GetOne(fmt.Sprintf("user_email_index:%s", email), &index)
	if err != nil {
		return nil, "", err
	}
	// Fetch user from account scope
	var u user.User
	err = s.getScopedSealed(index.AccountID, "user", index.UserID, &u)
	if err != nil {
		return nil, "", err
	}
	return &u, index.AccountID, nil
}

// GetUserByID returns a user by ID within an account
func (s *Store) GetUserByID(accountID, userID string) (*user.User, error) {
	var u user.User
	err := s.getScopedSealed(accountID, "user", userID, &u)
	return &u, err
}

// GetUserByPublicKey returns the identity behind a NATS public key within
// an account. It is what the role gates (RequireRole, RequireAdmin) look up
// after a bearer token validates. Users are found first; when no user has
// the key, an agent and then a service record with it is returned as a
// *user.User synthesized from its UserBase, so an agent or service whose
// JWT carries roles passes the same gates a user with those roles would.
// Agents and services have no roles unless a super admin grants them, so
// the fallback escalates nothing by itself.
func (s *Store) GetUserByPublicKey(accountID, publicKey string) (*user.User, error) {
	var u user.User
	match := fieldIs("publicKey", publicKey)
	err := s.findScopedSealed(accountID, "user", match, &u)
	if err == nil && u.PublicKey == publicKey {
		return &u, nil
	}
	var agent user.Agent
	aerr := s.findScopedSealed(accountID, "agent", match, &agent)
	if aerr == nil && agent.PublicKey == publicKey {
		return &user.User{UserBase: agent.UserBase, FirstName: agent.Hostname}, nil
	}
	var service user.Service
	serr := s.findScopedSealed(accountID, "service", match, &service)
	if serr == nil && service.PublicKey == publicKey {
		return &user.User{UserBase: service.UserBase, FirstName: service.Name}, nil
	}
	// No identity has the key: an empty user and no error. A lookup that
	// failed is told, whichever it was: the key may be the one it missed.
	return &u, cmp.Or(err, aerr, serr)
}

// UserDisplayName is the name a person reads for a user: "First Last"
// when the user has either, else the email.
func UserDisplayName(u *user.User) string {
	if name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName)); name != "" {
		return name
	}
	return u.Email
}

// IdentitiesByPublicKey finds which of the NATS public keys belong to an
// identity of the account and tells the kinds apart, where
// GetUserByPublicKey folds agents and services into a *user.User. A key
// held by a user is the user's, else an agent's, else a service's, the
// order GetUserByPublicKey looks them up in. It lists the account's
// users, agents and services at most once each, however many keys are
// asked, and skips a list once every key is found. A key no identity
// holds is absent from the answer.
func (s *Store) IdentitiesByPublicKey(accountID string, publicKeys []string) (map[string]IdentityName, error) {
	found := map[string]IdentityName{}
	want := map[string]bool{}
	for _, k := range publicKeys {
		if k != "" {
			want[k] = true
		}
	}
	take := func(publicKey string, id IdentityName) {
		if want[publicKey] {
			if _, ok := found[publicKey]; !ok {
				found[publicKey] = id
			}
		}
	}
	if len(want) == 0 {
		return found, nil
	}
	users, err := s.GetUsers(accountID)
	if err != nil {
		return nil, err
	}
	for i := range *users {
		u := &(*users)[i]
		take(u.PublicKey, IdentityName{Kind: IdentityKindUser, Name: UserDisplayName(u)})
	}
	if len(found) == len(want) {
		return found, nil
	}
	agents, err := s.GetAgents(accountID)
	if err != nil {
		return nil, err
	}
	for _, a := range *agents {
		take(a.PublicKey, IdentityName{Kind: IdentityKindAgent, Name: a.DisplayName()})
	}
	if len(found) == len(want) {
		return found, nil
	}
	services, err := s.GetServices(accountID)
	if err != nil {
		return nil, err
	}
	for _, sv := range *services {
		take(sv.PublicKey, IdentityName{Kind: IdentityKindService, Name: sv.Name})
	}
	return found, nil
}

// GetUserByName returns a user by name within an account
func (s *Store) GetUserByName(accountID, name string) (*user.User, error) {
	var u user.User
	err := s.findScopedSealed(accountID, "user", fieldIs("name", name), &u)
	return &u, err
}

// DeleteUser deletes a user and their email index
func (s *Store) DeleteUser(accountID, userID string) error {
	s.users.Lock()
	defer s.users.Unlock()
	// Get user first to delete email index
	var u user.User
	err := s.GetScoped(accountID, "user", userID, &u)
	if err == nil && u.Email != "" {
		// Only remove the email index if it still points to this user, so
		// deleting one account's user cannot drop another account's index
		// entry for a colliding email.
		var index UserEmailIndex
		if idxErr := s.GetOne(fmt.Sprintf("user_email_index:%s", u.Email), &index); idxErr == nil {
			if index.AccountID == accountID && index.UserID == userID {
				s.DeleteOneByKey(fmt.Sprintf("user_email_index:%s", u.Email))
			}
		}
	}
	// Their Telegram link, link code and TOTP enrolment go with them
	// (docs/TELEGRAM.md).
	if err := s.deleteTelegramOf(accountID, userID); err != nil {
		return err
	}
	if err := s.deleteTOTP(accountID, userID); err != nil {
		return err
	}
	return s.DeleteScoped(accountID, "user", userID)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Agent (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////

// NewAgent creates and stores an agent. The agent is named userConfig.Name, which must be a free DNS label
// (ErrAgentNameInvalid, ErrAgentNameTaken), or when that is empty a free
// name made from its hostname or host id.
func (s *Store) NewAgent(userConfig *user.UserConfig) (*user.Agent, error) {
	if s.isHostAccount(userConfig.AccountID) {
		return &user.Agent{}, ErrHostAccount
	}
	signingKeyPair, err := s.GetAccountKeyPair(userConfig.AccountID)
	if err != nil {
		return &user.Agent{}, err
	}
	s.agentNames.Lock()
	defer s.agentNames.Unlock()
	name, err := s.assignAgentName(userConfig.AccountID, userConfig.Name, userConfig.Hostname, userConfig.HostID)
	if err != nil {
		return &user.Agent{}, err
	}
	agent, err := user.NewAgent(userConfig, signingKeyPair)
	if err != nil {
		return &user.Agent{}, err
	}
	agent.Name = name
	err = s.PutAgent(userConfig.AccountID, agent)
	if err != nil {
		return &user.Agent{}, err
	}
	return agent, nil
}

// PutAgent stores an agent with account scoping
func (s *Store) PutAgent(accountID string, agent *user.Agent) error {
	return s.putScopedSealed(accountID, "agent", agent.HostID, agent)
}

// GetAgents returns all agents for an account
func (s *Store) GetAgents(accountID string) (*[]user.Agent, error) {
	agents := make([]user.Agent, 0)
	err := listScopedSealed(s, accountID, "agent", &agents)
	return &agents, err
}

// GetAgentsStream streams agents for an account
func (s *Store) GetAgentsStream(w io.Writer, wg *sync.WaitGroup, accountID string) {
	s.GetScopedStreamProjected(w, wg, accountID, &store.Query{
		Prefix: "agent",
	}, stripFields("seed", "token"))
}

// GetAgentByHostID returns an agent by host ID within an account
func (s *Store) GetAgentByHostID(accountID, hostID string) (*user.Agent, error) {
	var agent user.Agent
	err := s.getScopedSealed(accountID, "agent", hostID, &agent)
	if err != nil {
		return &user.Agent{}, err
	}
	if agent.HostID == "" {
		return &user.Agent{}, errors.New("agent does not exist")
	}
	return &agent, nil
}

// DeleteAgent deletes an agent from an account
func (s *Store) DeleteAgent(accountID, hostID string) error {
	return s.DeleteScoped(accountID, "agent", hostID)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Service (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////
func (s *Store) NewService(userConfig *user.UserConfig) (*user.Service, error) {
	signingKeyPair, err := s.GetAccountKeyPair(userConfig.AccountID)
	if err != nil {
		return &user.Service{}, err
	}
	service, err := user.NewService(userConfig, signingKeyPair)
	if err != nil {
		return &user.Service{}, err
	}
	err = s.PutService(userConfig.AccountID, service)
	if err != nil {
		return &user.Service{}, err
	}
	return service, nil
}

// PutService stores a service with account scoping
// DeleteService removes a service identity from an account.
func (s *Store) DeleteService(accountID, id string) error {
	return s.DeleteScoped(accountID, "service", id)
}

func (s *Store) PutService(accountID string, service *user.Service) error {
	return s.putScopedSealed(accountID, "service", service.ID, service)
}

// GetServices returns all services for an account
func (s *Store) GetServices(accountID string) (*[]user.Service, error) {
	services := make([]user.Service, 0)
	err := listScopedSealed(s, accountID, "service", &services)
	return &services, err
}

// GetServicesStream streams services for an account
func (s *Store) GetServicesStream(w io.Writer, wg *sync.WaitGroup, accountID string) {
	s.GetScopedStreamProjected(w, wg, accountID, &store.Query{
		Prefix: "service",
	}, stripFields("seed", "token"))
}

// GetServiceByID returns a service by ID within an account
func (s *Store) GetServiceByID(accountID, serviceID string) (*user.Service, error) {
	var service user.Service
	err := s.getScopedSealed(accountID, "service", serviceID, &service)
	return &service, err
}

// GetServiceByName returns a service by name within an account
func (s *Store) GetServiceByName(accountID, name string) (*user.Service, error) {
	var service user.Service
	err := s.findScopedSealed(accountID, "service", fieldIs("name", name), &service)
	return &service, err
}

// ///////////////////////////////////////////////////////////////////////////////////////
// UserPassword (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutUserPassword stores a user password with account scoping
func (s *Store) PutUserPassword(accountID string, userPassword *user.UserPassword) error {
	return s.PutScoped(accountID, "userPassword", userPassword.ID, userPassword)
}

// GetUserPassword returns a user password within an account
func (s *Store) GetUserPassword(accountID, userID string) (user.UserPassword, error) {
	var userPassword user.UserPassword
	err := s.GetScoped(accountID, "userPassword", userID, &userPassword)
	return userPassword, err
}

/////////////////////////////////////////////////////////////////////////////////////////
// Operator
/////////////////////////////////////////////////////////////////////////////////////////

func (s *Store) NewOperator(operatorConfig user.OperatorConfig) (user.Operator, error) {
	operator, err := user.NewOperator(operatorConfig)
	if err != nil {
		return user.Operator{}, err
	}
	err = s.PutOperator(operator)
	if err != nil {
		return user.Operator{}, err
	}
	return operator, nil
}
func (s *Store) PutOperator(operator user.Operator) error {
	return s.putSealed(operatorKeyPrefix+operator.ID, operator)
}
func (s *Store) GetOperators() (*[]user.Operator, error) {
	operators := make([]user.Operator, 0)
	err := listSealed(s, operatorKeyPrefix, &operators)
	return &operators, err
}
func (s *Store) GetOperatorsStream(w io.Writer, wg *sync.WaitGroup) {
	s.GetStreamProjected(w, wg, &store.Query{
		Prefix: "operator",
	}, stripFields("seed"))
}
func (s *Store) GetOperatorByID(id string) (user.Operator, error) {
	var o user.Operator
	err := s.getSealed(operatorKeyPrefix+id, &o)
	return o, err
}
func (s *Store) GetOperatorKeyPair(id string) (nkeys.KeyPair, error) {
	var kp nkeys.KeyPair
	operator, err := s.GetOperatorByID(id)
	if err != nil {
		return kp, err
	}
	return nkeys.FromSeed([]byte(operator.Seed))
}
func (s *Store) GetOperatorPublicKey(id string) (string, error) {
	kp, err := s.GetOperatorKeyPair(id)
	if err != nil {
		return "", err
	}
	return kp.PublicKey()
}
func (s *Store) GetOperatorByName(name string) (user.Operator, error) {
	var operator user.Operator
	err := s.findSealed(operatorKeyPrefix, fieldIs("name", name), &operator)
	return operator, err
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Activity (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutActivity stores an activity with account scoping
func (s *Store) PutActivity(accountID string, activity user.Activity) error {
	return s.PutScoped(accountID, "activity", activity.ID, activity)
}

// GetActivities returns all activities for an account
func (s *Store) GetActivities(accountID string) (*[]user.Activity, error) {
	activities := make([]user.Activity, 0)
	err := s.ListScoped(accountID, "activity", &activities)
	return &activities, err
}

// GetActivityStream streams activities for an account
func (s *Store) GetActivityStream(w io.Writer, wg *sync.WaitGroup, accountID string) {
	s.GetScopedStream(w, wg, accountID, &store.Query{
		Prefix: "activity",
	})
}

// GetActivity returns an activity by ID within an account
func (s *Store) GetActivity(accountID, activityID string) (user.Activity, error) {
	var activity user.Activity
	err := s.GetScoped(accountID, "activity", activityID, &activity)
	return activity, err
}

// UpdateActivity updates an existing activity within an account
func (s *Store) UpdateActivity(accountID string, a user.Activity) error {
	activity, err := s.GetActivity(accountID, a.ID)
	if err != nil {
		return err
	}
	activity.Update(a)
	err = s.PutActivity(accountID, activity)
	if err != nil {
		return err
	}
	return nil
}

/////////////////////////////////////////////////////////////////////////////////////////
// Account
/////////////////////////////////////////////////////////////////////////////////////////

// NewAccount makes an account. Names are not unique, but for those the
// platform or its host finds an account by: a second one of such a name is
// refused (ErrAccountNameReserved).
func (s *Store) NewAccount(accountConfig user.AccountConfig) (user.Account, error) {
	if taken, err := s.accountNameTaken(accountConfig.Name); err != nil {
		return user.Account{}, err
	} else if taken {
		return user.Account{}, ErrAccountNameReserved
	}
	signingKeyPair, err := s.GetOperatorKeyPair(accountConfig.OperatorID)
	if err != nil {
		return user.Account{}, err
	}
	account, err := user.NewAccount(accountConfig, signingKeyPair)
	if err != nil {
		return user.Account{}, err
	}
	err = s.PutAccount(account)
	if err != nil {
		return user.Account{}, err
	}
	return account, nil
}

// EnableAccountsJetStream signs every account but the system account and
// the nodes account again with user.JetStreamLimits when its JWT has no
// JetStream limits, and saves it, so the account resolver serves the new
// JWT. It returns the accounts it
// changed; a second run changes none. Accounts created before the admin
// issued JetStream limits need it once.
func (s *Store) EnableAccountsJetStream(operatorID, systemAccountID string) ([]user.Account, error) {
	signingKeyPair, err := s.GetOperatorKeyPair(operatorID)
	if err != nil {
		return nil, err
	}
	accounts, err := s.GetAccounts()
	if err != nil {
		return nil, err
	}
	changed := make([]user.Account, 0)
	// The nodes account (EnableNodes) has no JetStream either.
	nodesAccountID := s.nodesAccountID()
	for _, account := range *accounts {
		if account.ID == systemAccountID || account.Token == "" || (nodesAccountID != "" && account.ID == nodesAccountID) {
			continue
		}
		ok, err := account.EnableJetStream(signingKeyPair)
		if err != nil {
			return changed, fmt.Errorf("account %s: %w", account.ID, err)
		}
		if !ok {
			continue
		}
		if err := s.PutAccount(account); err != nil {
			return changed, fmt.Errorf("account %s: %w", account.ID, err)
		}
		changed = append(changed, account)
	}
	return changed, nil
}

func (s *Store) PutAccount(account user.Account) error {
	return s.putSealed(accountKeyPrefix+account.ID, account)
}
func (s *Store) GetAccounts() (*[]user.Account, error) {
	accounts := make([]user.Account, 0)
	err := listSealed(s, accountKeyPrefix, &accounts)
	return &accounts, err
}
func (s *Store) GetAccountsStream(w io.Writer, wg *sync.WaitGroup) {
	s.GetStreamProjected(w, wg, &store.Query{
		Prefix: "account",
	}, stripFields("seed"))
}
func (s *Store) GetAccountByID(id string) (user.Account, error) {
	var a user.Account
	err := s.getSealed(accountKeyPrefix+id, &a)
	return a, err
}
func (s *Store) GetAccountKeyPair(id string) (nkeys.KeyPair, error) {
	var kp nkeys.KeyPair
	account, err := s.GetAccountByID(id)
	if err != nil {
		return kp, err
	}
	return nkeys.FromSeed([]byte(account.Seed))
}
func (s *Store) GetAccountPublicKey(id string) (string, error) {
	kp, err := s.GetAccountKeyPair(id)
	if err != nil {
		return "", err
	}
	return kp.PublicKey()
}

// AccountExists answers whether accountID names an account on record. An
// ID that could not be one (empty, or holding ':') names none.
func (s *Store) AccountExists(accountID string) (bool, error) {
	if accountID == "" || strings.Contains(accountID, ":") {
		return false, nil
	}
	err := s.View(func(tx *store.Tx) error {
		_, err := tx.Get(accountKeyPrefix + accountID)
		return err
	})
	if errors.Is(err, badger.ErrKeyNotFound) {
		return false, nil
	}
	return err == nil, err
}

// notOnRecord reports whether a read failed because there is no such
// record, rather than because the record could not be read.
func notOnRecord(err error) bool { return errors.Is(err, badger.ErrKeyNotFound) }

func (s *Store) DeleteAccount(accountID string) error {
	return s.DeleteOneByKey(fmt.Sprintf("account:%s", accountID))
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Service Endpoints
// Endpoints are unique by URL
// ///////////////////////////////////////////////////////////////////////////////////////
func (s *Store) PutServiceEndpoint(serviceEndpoint ServiceEndpoint) error {
	return s.PutOne(fmt.Sprintf("%s:%s", "serviceendpoint", serviceEndpoint.Kind), serviceEndpoint)
}

func (s *Store) PutServiceEndpointsMap(serviceEndpoints map[string]ServiceEndpoint) error {
	for _, serviceEndpoint := range serviceEndpoints {
		err := s.PutOne(fmt.Sprintf("%s:%s", "serviceendpoint", serviceEndpoint.Kind), serviceEndpoint)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeleteServiceEndpoint(serviceEndpoint ServiceEndpoint) error {
	return s.DeleteOneByKey(fmt.Sprintf("%s:%s", "serviceendpoint", serviceEndpoint.Kind))
}

func (s *Store) GetServiceEndpoints() (map[string]ServiceEndpoint, error) {
	serviceEndpoints := make([]ServiceEndpoint, 0)
	seMap := make(map[string]ServiceEndpoint)
	err := s.Get("serviceendpoint", &serviceEndpoints)
	for _, serviceEndpoint := range serviceEndpoints {
		seMap[serviceEndpoint.Kind] = serviceEndpoint
	}
	return seMap, err
}

func (s *Store) GetServiceEndpointsByKind(kind string) (*[]ServiceEndpoint, error) {
	serviceEndpoints := make([]ServiceEndpoint, 0)
	err := s.Get(fmt.Sprintf("%s:%s", "serviceendpoint", kind), &serviceEndpoints)
	return &serviceEndpoints, err
}

func (s *Store) GetServiceEndpointsStream(w io.Writer, wg *sync.WaitGroup) {
	s.GetStream(w, wg, &store.Query{
		Prefix: "serviceendpoint",
	})
}
func (s *Store) GetServiceEndpointsByKindStream(w io.Writer, wg *sync.WaitGroup, kind string) {
	s.GetStream(w, wg, &store.Query{
		Prefix: fmt.Sprintf("%s:%s", "serviceendpoint", kind),
	})
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Proxy Config
// ///////////////////////////////////////////////////////////////////////////////////////
const PROXY_CONFIG_KEY = "proxy_config"

func (s *Store) PutProxyConfig(config ProxyConfig) error {
	return s.PutOne(PROXY_CONFIG_KEY, config)
}

func (s *Store) GetProxyConfig() (*ProxyConfig, error) {
	var config ProxyConfig
	err := s.GetOne(PROXY_CONFIG_KEY, &config)
	if err != nil {
		return nil, err
	}
	return &config, nil
}

func (s *Store) DeleteProxyConfig() error {
	return s.DeleteOneByKey(PROXY_CONFIG_KEY)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// API Tokens (Account-Scoped)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutAPIToken stores an API token. The scope decides the key: user-scoped
// tokens live under the owner's public key, account-scoped ones under
// APITokenAccountOwner. The secret is sealed before it is written; the
// caller's copy is left untouched.
func (s *Store) PutAPIToken(accountID string, token *APIToken) error {
	if token == nil {
		return errors.New("api token is nil")
	}
	token.Normalize()
	if err := token.Validate(); err != nil {
		return err
	}
	key, err := token.storeKey()
	if err != nil {
		return err
	}
	return s.putScopedSealed(accountID, "apitoken", key, token)
}

// getAPITokenByKey reads one record, opens the secret, and normalizes it.
func (s *Store) getAPITokenByKey(accountID, key string) (*APIToken, error) {
	var token APIToken
	if err := s.getScopedSealed(accountID, "apitoken", key, &token); err != nil {
		return nil, err
	}
	token.Normalize()
	return &token, nil
}

// GetAPIToken retrieves a user-scoped token by owner and name.
func (s *Store) GetAPIToken(accountID, userID, name string) (*APIToken, error) {
	key, err := apiTokenKey(APITokenScopeUser, userID, name)
	if err != nil {
		return nil, err
	}
	return s.getAPITokenByKey(accountID, key)
}

// GetAccountAPIToken retrieves an account-scoped token by name.
func (s *Store) GetAccountAPIToken(accountID, name string) (*APIToken, error) {
	key, _ := apiTokenKey(APITokenScopeAccount, "", name)
	return s.getAPITokenByKey(accountID, key)
}

// GetAPITokenVisibleTo resolves name for a user: their own user-scoped token
// first, then an account-scoped one. Backend callers that act on behalf of a
// user should use this rather than GetAPIToken.
func (s *Store) GetAPITokenVisibleTo(accountID, userID, name string) (*APIToken, error) {
	token, err := s.GetAPIToken(accountID, userID, name)
	if err == nil {
		return token, nil
	}
	return s.GetAccountAPIToken(accountID, name)
}

// listAPITokens returns every token in the account with secrets opened.
// A record whose secret cannot be opened (for example, sealed under a lost
// key) is skipped rather than failing the whole list.
func (s *Store) listAPITokens(accountID string) ([]APIToken, error) {
	tokens := make([]APIToken, 0)
	if err := listScopedSealed(s, accountID, "apitoken", &tokens); err != nil {
		return nil, err
	}
	for i := range tokens {
		tokens[i].Normalize()
	}
	return tokens, nil
}

func filterAPITokens(tokens []APIToken, keep func(*APIToken) bool) []APIToken {
	filtered := make([]APIToken, 0, len(tokens))
	for i := range tokens {
		if keep(&tokens[i]) {
			filtered = append(filtered, tokens[i])
		}
	}
	return filtered
}

// GetAPITokensByUser retrieves the user-scoped tokens a user owns.
func (s *Store) GetAPITokensByUser(accountID, userID string) ([]APIToken, error) {
	all, err := s.listAPITokens(accountID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(all, func(t *APIToken) bool {
		return t.Scope == APITokenScopeUser && t.UserID == userID
	}), nil
}

// GetAccountAPITokens retrieves every account-scoped token in the account.
func (s *Store) GetAccountAPITokens(accountID string) ([]APIToken, error) {
	all, err := s.listAPITokens(accountID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(all, func(t *APIToken) bool {
		return t.Scope == APITokenScopeAccount
	}), nil
}

// GetAPITokensVisibleTo retrieves the tokens a user can see: their own
// user-scoped tokens plus every account-scoped token.
func (s *Store) GetAPITokensVisibleTo(accountID, userID string) ([]APIToken, error) {
	all, err := s.listAPITokens(accountID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(all, func(t *APIToken) bool {
		return t.Scope == APITokenScopeAccount || t.UserID == userID
	}), nil
}

// GetAPITokensByType retrieves a user's own tokens of a given type.
func (s *Store) GetAPITokensByType(accountID, userID string, tokenType APITokenType) ([]APIToken, error) {
	own, err := s.GetAPITokensByUser(accountID, userID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(own, func(t *APIToken) bool { return t.Type == tokenType }), nil
}

// GetAPITokensVisibleToByType retrieves the tokens of a type a user can see.
func (s *Store) GetAPITokensVisibleToByType(accountID, userID string, tokenType APITokenType) ([]APIToken, error) {
	visible, err := s.GetAPITokensVisibleTo(accountID, userID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(visible, func(t *APIToken) bool { return t.Type == tokenType }), nil
}

// GetAPITokensByResource retrieves the tokens a user can see that are
// associated with a resource. This is how a backend finds the credential
// for the thing it is about to call on the user's behalf.
func (s *Store) GetAPITokensByResource(accountID, userID, resourceType, resourceID string) ([]APIToken, error) {
	visible, err := s.GetAPITokensVisibleTo(accountID, userID)
	if err != nil {
		return nil, err
	}
	return filterAPITokens(visible, func(t *APIToken) bool {
		return t.Metadata.ResourceType == resourceType && t.Metadata.ResourceID == resourceID
	}), nil
}

// DeleteAPIToken deletes a user-scoped token.
func (s *Store) DeleteAPIToken(accountID, userID, name string) error {
	key, err := apiTokenKey(APITokenScopeUser, userID, name)
	if err != nil {
		return err
	}
	return s.DeleteScoped(accountID, "apitoken", key)
}

// DeleteAccountAPIToken deletes an account-scoped token.
func (s *Store) DeleteAccountAPIToken(accountID, name string) error {
	key, _ := apiTokenKey(APITokenScopeAccount, "", name)
	return s.DeleteScoped(accountID, "apitoken", key)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// OAuth User
// ///////////////////////////////////////////////////////////////////////////////////////

// NewOAuthUser creates a new OAuth user without password
func (s *Store) NewOAuthUser(config *user.OAuthUserConfig) (*user.User, error) {
	if s.isHostAccount(config.AccountID) {
		return &user.User{}, ErrHostAccount
	}
	signingKeyPair, err := s.GetAccountKeyPair(config.AccountID)
	if err != nil {
		return &user.User{}, err
	}
	u, err := user.NewOAuthUser(config, signingKeyPair)
	if err != nil {
		return &user.User{}, err
	}
	err = s.PutUser(config.AccountID, u)
	if err != nil {
		return &user.User{}, err
	}
	return u, nil
}

// ///////////////////////////////////////////////////////////////////////////////////////
// OAuth Identity (Account-Scoped with Global Index)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutOAuthIdentity stores an OAuth identity with account scoping and global index
func (s *Store) PutOAuthIdentity(accountID string, identity *user.OAuthIdentity) error {
	key := fmt.Sprintf("%s:%s", identity.Provider, identity.Subject)
	// Store identity in account scope
	err := s.PutScoped(accountID, "oauth", key, identity)
	if err != nil {
		return err
	}
	// Maintain global index for cross-account OAuth lookup
	index := &OAuthIndex{AccountID: accountID, UserID: identity.UserID}
	return s.PutOne(fmt.Sprintf("oauth_index:%s", key), index)
}

// GetOAuthIdentityBySubject retrieves an OAuth identity by provider and subject using the global index
// Returns the identity, accountID, and any error
func (s *Store) GetOAuthIdentityBySubject(provider, subject string) (*user.OAuthIdentity, string, error) {
	key := fmt.Sprintf("%s:%s", provider, subject)
	// Look up global index to find account
	var index OAuthIndex
	err := s.GetOne(fmt.Sprintf("oauth_index:%s", key), &index)
	if err != nil {
		return nil, "", err
	}
	// Fetch identity from account scope
	var identity user.OAuthIdentity
	err = s.GetScoped(index.AccountID, "oauth", key, &identity)
	if err != nil {
		return nil, "", err
	}
	return &identity, index.AccountID, nil
}

// GetOAuthIdentityByUserID retrieves an OAuth identity by user ID within an account
func (s *Store) GetOAuthIdentityByUserID(accountID, userID string) (*user.OAuthIdentity, error) {
	var identity user.OAuthIdentity
	filters := make([]store.Filter, 0)
	filters = append(filters, store.Filter{Path: "user_id", Value: userID})
	err := s.GetScopedByFilter(accountID, "oauth", &filters, &identity)
	if err != nil {
		return nil, err
	}
	return &identity, nil
}

// DeleteOAuthIdentity deletes an OAuth identity and its index
func (s *Store) DeleteOAuthIdentity(accountID, provider, subject string) error {
	key := fmt.Sprintf("%s:%s", provider, subject)
	// Delete global index
	s.DeleteOneByKey(fmt.Sprintf("oauth_index:%s", key))
	// Delete from account scope
	return s.DeleteScoped(accountID, "oauth", key)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// OIDC Connections (Account-Scoped with Global Slug Index)
//
// Exactly one connection per account, stored under a fixed sub-key. A global
// index (oidc_slug_index:{slug}) maps the per-tenant login slug to its account
// so slug-routed handlers can resolve a connection without knowing the account.
// ///////////////////////////////////////////////////////////////////////////////////////

const oidcConnectionKey = "connection"

func oidcSlugIndexKey(slug string) string {
	return fmt.Sprintf("oidc_slug_index:%s", slug)
}

// GetOIDCConnectionByAccount returns the OIDC connection for an account, or an
// error if none is configured.
func (s *Store) GetOIDCConnectionByAccount(accountID string) (*user.OIDCConnection, error) {
	var conn user.OIDCConnection
	err := s.getScopedSealed(accountID, "oidcconn", oidcConnectionKey, &conn)
	if err != nil {
		return nil, err
	}
	return &conn, nil
}

// GetOIDCConnectionBySlug resolves a connection via the global slug index:
// the connection of the account the slug names, while it still has that
// slug. A slug the account renamed or whose connection it deleted resolves
// to nothing (badger.ErrKeyNotFound).
func (s *Store) GetOIDCConnectionBySlug(slug string) (*user.OIDCConnection, error) {
	var index OIDCSlugIndex
	if err := s.GetOne(oidcSlugIndexKey(slug), &index); err != nil {
		return nil, err
	}
	conn, err := s.GetOIDCConnectionByAccount(index.AccountID)
	if err != nil {
		return nil, err
	}
	if conn.Slug != slug {
		return nil, badger.ErrKeyNotFound
	}
	return conn, nil
}

// PutOIDCConnection stores an account's OIDC connection and maintains the global
// slug index. Slug uniqueness is enforced across accounts: it is rejected if the
// slug maps to a different account. A slug stays reserved to its account
// once claimed, after a rename or a delete of the connection too, so that a
// sign-in link an account handed out never leads to another account's
// connection; only DeleteAccountData releases an account's slugs.
func (s *Store) PutOIDCConnection(accountID string, conn *user.OIDCConnection) error {
	conn.AccountID = accountID

	// Reject a slug already claimed by a different account.
	var existingIdx OIDCSlugIndex
	if err := s.GetOne(oidcSlugIndexKey(conn.Slug), &existingIdx); err == nil {
		if existingIdx.AccountID != accountID {
			return fmt.Errorf("oidc slug %q is already in use", conn.Slug)
		}
	}

	if err := s.putScopedSealed(accountID, "oidcconn", oidcConnectionKey, conn); err != nil {
		return err
	}
	return s.PutOne(oidcSlugIndexKey(conn.Slug), &OIDCSlugIndex{AccountID: accountID})
}

// DeleteOIDCConnection removes an account's OIDC connection. Its slug stays
// reserved to the account (PutOIDCConnection).
func (s *Store) DeleteOIDCConnection(accountID string) error {
	return s.DeleteScoped(accountID, "oidcconn", oidcConnectionKey)
}

// ResolveFederatedIdentity looks up a federated identity by OIDC issuer and
// subject. It first tries the issuer-based provider key
// (user.ProviderKeyForIssuer); when the issuer is Google it falls back to the
// legacy "google" provider key so identities created by the deprecated bespoke
// Google flow still resolve. It returns the identity, its account ID, the
// provider key it was found under (so the caller can lazily migrate), and any
// error.
func (s *Store) ResolveFederatedIdentity(issuerURL, subject string) (*user.OAuthIdentity, string, string, error) {
	providerKey := user.ProviderKeyForIssuer(issuerURL)
	identity, accountID, err := s.GetOAuthIdentityBySubject(providerKey, subject)
	if err == nil && identity != nil {
		return identity, accountID, providerKey, nil
	}
	if issuerURL == user.GoogleIssuerURL {
		legacyIdentity, legacyAccountID, legacyErr := s.GetOAuthIdentityBySubject(user.LegacyGoogleProvider, subject)
		if legacyErr == nil && legacyIdentity != nil {
			return legacyIdentity, legacyAccountID, user.LegacyGoogleProvider, nil
		}
	}
	return nil, "", "", err
}

// ResolveFederatedIdentityScoped looks up a federated identity WITHIN a specific
// account. Per-tenant OIDC login already knows the account (slug -> connection
// -> account), so the account-scoped identity record is read directly rather
// than through the global oauth_index. This is what keeps two tenants that use
// the same public issuer (for example both configuring Google) from cross-
// linking on a shared (issuer, subject): each tenant resolves only its own
// account's identity. Returns the identity, the provider key it was found under
// (for lazy migration), and any error.
func (s *Store) ResolveFederatedIdentityScoped(accountID, issuerURL, subject string) (*user.OAuthIdentity, string, error) {
	providerKey := user.ProviderKeyForIssuer(issuerURL)
	key := fmt.Sprintf("%s:%s", providerKey, subject)
	var identity user.OAuthIdentity
	if err := s.GetScoped(accountID, "oauth", key, &identity); err == nil && identity.UserID != "" {
		return &identity, providerKey, nil
	}
	// Fall back to the legacy Google provider key, still scoped to this account.
	if issuerURL == user.GoogleIssuerURL {
		legacyKey := fmt.Sprintf("%s:%s", user.LegacyGoogleProvider, subject)
		var legacy user.OAuthIdentity
		if err := s.GetScoped(accountID, "oauth", legacyKey, &legacy); err == nil && legacy.UserID != "" {
			return &legacy, user.LegacyGoogleProvider, nil
		}
	}
	return nil, "", fmt.Errorf("federated identity not found for account %s", accountID)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// OAuth State (for CSRF protection during OAuth flow)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutOAuthState stores an OAuth state with TTL
func (s *Store) PutOAuthState(state *user.OAuthState) error {
	return s.PutOne(fmt.Sprintf("oauthstate:%s", state.State), state)
}

// GetOAuthState retrieves an OAuth state
func (s *Store) GetOAuthState(state string) (*user.OAuthState, error) {
	var oauthState user.OAuthState
	err := s.GetOne(fmt.Sprintf("oauthstate:%s", state), &oauthState)
	if err != nil {
		return nil, err
	}
	return &oauthState, nil
}

// DeleteOAuthState deletes an OAuth state
func (s *Store) DeleteOAuthState(state string) error {
	return s.DeleteOneByKey(fmt.Sprintf("oauthstate:%s", state))
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Invitation (Account-Scoped with Global Index)
// ///////////////////////////////////////////////////////////////////////////////////////

// PutInvitation stores an invitation with account scoping and global token index
func (s *Store) PutInvitation(inv *user.Invitation) error {
	// Store invitation in account scope
	err := s.PutScoped(inv.AccountID, "invitation", inv.Token, inv)
	if err != nil {
		return err
	}
	// Maintain global index for cross-account token lookup
	index := &InvitationIndex{AccountID: inv.AccountID}
	return s.PutOne(fmt.Sprintf("invitation_index:%s", inv.Token), index)
}

// GetInvitationByToken retrieves an invitation by its token using the global index
// Returns the invitation and any error
func (s *Store) GetInvitationByToken(token string) (*user.Invitation, error) {
	// Look up global index to find account
	var index InvitationIndex
	err := s.GetOne(fmt.Sprintf("invitation_index:%s", token), &index)
	if err != nil {
		return nil, err
	}
	// Fetch invitation from account scope
	var inv user.Invitation
	err = s.GetScoped(index.AccountID, "invitation", token, &inv)
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// GetInvitationsByAccount retrieves all invitations for an account (now naturally scoped)
func (s *Store) GetInvitationsByAccount(accountID string) ([]*user.Invitation, error) {
	invitations := make([]user.Invitation, 0)
	err := s.ListScoped(accountID, "invitation", &invitations)
	if err != nil {
		return nil, err
	}
	// Convert to pointer slice
	result := make([]*user.Invitation, len(invitations))
	for i := range invitations {
		result[i] = &invitations[i]
	}
	return result, nil
}

// ErrInvitationNotFound: no invitation of the account has the id.
var ErrInvitationNotFound = errors.New("invitation not found")

// GetInvitationByID finds the invitation of the account with the id (not
// its token) by a scan of the account's invitations.
func (s *Store) GetInvitationByID(accountID, id string) (*user.Invitation, error) {
	if accountID == "" || id == "" {
		return nil, ErrInvitationNotFound
	}
	invitations, err := s.GetInvitationsByAccount(accountID)
	if err != nil {
		return nil, err
	}
	for _, inv := range invitations {
		if inv.ID == id {
			return inv, nil
		}
	}
	return nil, ErrInvitationNotFound
}

// UpdateInvitation updates an existing invitation
func (s *Store) UpdateInvitation(inv *user.Invitation) error {
	// Store in account scope (index already exists)
	return s.PutScoped(inv.AccountID, "invitation", inv.Token, inv)
}

// DeleteInvitation deletes an invitation by token
func (s *Store) DeleteInvitation(token string) error {
	// Look up the account first
	var index InvitationIndex
	err := s.GetOne(fmt.Sprintf("invitation_index:%s", token), &index)
	if err != nil {
		return err
	}
	// Delete global index
	s.DeleteOneByKey(fmt.Sprintf("invitation_index:%s", token))
	// Delete from account scope
	return s.DeleteScoped(index.AccountID, "invitation", token)
}

// ///////////////////////////////////////////////////////////////////////////////////////
// Utilities
// ///////////////////////////////////////////////////////////////////////////////////////

// ValidateUserPassword validates a password for a user within an account
func (s *Store) ValidateUserPassword(accountID, userID, password string) (bool, error) {
	up, err := s.GetUserPassword(accountID, userID)
	if err != nil {
		return false, fmt.Errorf("issue with GetUserPassword: %v", err)
	}
	return user.ValidatePassword(up.PasswordHash, password), nil
}

// accountIndexPrefixes are the unscoped indexes whose entries name an
// account: e-mail addresses, OAuth subjects, invitation tokens and the OIDC
// slugs the account has claimed.
var accountIndexPrefixes = []string{"user_email_index:", "oauth_index:", "invitation_index:", "oidc_slug_index:"}

// DeleteAccountData deletes everything of an account but its record: every
// record scoped to it ({accountID}:...), the entries of the e-mail, OAuth,
// invitation and OIDC slug indexes that name it, and its users' Telegram
// links and link codes. The account record itself is DeleteAccount's.
func (s *Store) DeleteAccountData(accountID string) error {
	if _, err := scopedRecordPrefix(accountID, "user"); err != nil {
		return err
	}
	// The connection goes here; the slugs it claimed go with the other
	// index entries below.
	if _, err := s.GetOIDCConnectionByAccount(accountID); err == nil {
		if delErr := s.DeleteOIDCConnection(accountID); delErr != nil {
			return fmt.Errorf("failed to delete oidc connection: %v", delErr)
		}
	}
	if err := s.deleteTelegramOf(accountID, ""); err != nil {
		return fmt.Errorf("failed to delete telegram links: %v", err)
	}
	// Index entries name the account in their value; one that does not
	// parse is left alone.
	var stale []string
	err := s.View(func(tx *store.Tx) error {
		for _, prefix := range accountIndexPrefixes {
			err := tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, value []byte) error {
				var idx struct {
					AccountID string `json:"account_id"`
				}
				if json.Unmarshal(value, &idx) == nil && idx.AccountID == accountID {
					stale = append(stale, key)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to read the account's index entries: %v", err)
	}
	for start := 0; start < len(stale); start += sealPassBatch {
		batch := stale[start:min(start+sealPassBatch, len(stale))]
		if err := s.Update(func(tx *store.Tx) error {
			for _, key := range batch {
				if err := tx.Delete(key); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("failed to delete the account's index entries: %v", err)
		}
	}
	if err := s.DeleteByPrefix(accountID + ":"); err != nil {
		return fmt.Errorf("failed to delete the account's records: %v", err)
	}
	return nil
}
