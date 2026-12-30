package admin

import (
	"errors"
	"slices"

	"github.com/bboxsys/platform/user"
)

// The accounts the host keeps for its own services: one for each thing that
// has to be apart from every other client of NATS, such as the streams of a
// work queue (docs/INSTALLATION.md, section 2).

// hostAccountPrefix + account id is the record of an account of the host's.
// It outlives the process: the account is held to it from the start, before
// the host has asked for it again.
const hostAccountPrefix = "hostaccount:"

// ErrHostAccount is returned when a user or an agent is to be made in an
// account the host keeps for its own services (EnsureHostAccount).
var ErrHostAccount = errors.New("admin: the account is the host's own and takes no user and no agent")

// ErrHostAccountTaken is EnsureHostAccount's error for a name that is
// already the account of somebody: they would have what the host keeps there.
var ErrHostAccountTaken = errors.New("admin: host account: an account of that name has users or agents")

type hostAccountRecord struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
}

// EnsureHostAccount answers the id of the account of that name, made on
// first use, and keeps it for the host's own services: no user and no agent
// is made in it, by any route or method, and it is not deleted. The one it
// answered before is the one it answers. An account that has the name already and is not the host's yet
// becomes it, with the services in it; one with a user or an agent is refused
// (ErrHostAccountTaken). It has JetStream as every account does, and nothing
// of the admin server listens in it: no collector of logs, metrics and usage,
// and not its API over NATS. Call it at every start, once the admin server
// is ready and before a session (NewServiceSessionByID) or a process
// (SetServiceProcesses) names it.
func (adminServer *AdminServer) EnsureHostAccount(name, description string) (string, error) {
	if name == "" || slices.Contains(platformAccountNames, name) {
		return "", errors.New("admin: host account: the name is the platform's or empty")
	}
	// Serialized with ServiceCredentials, which makes accounts by name too.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	account, err := adminServer.st.hostAccountNamed(name)
	if err != nil {
		return "", err
	}
	if account.ID == "" {
		if account, err = adminServer.st.GetAccountByName(name); err != nil {
			return "", err
		}
	}
	if account.ID == adminServer.AdminAccountID() && account.ID != "" {
		return "", errors.New("admin: host account: the name is the admin account's")
	}
	created := account.ID == ""
	if created {
		account, err = adminServer.st.NewAccount(user.AccountConfig{Name: name, Description: description, OperatorID: adminServer.OperatorID()})
		if err != nil {
			return "", err
		}
	}
	if !adminServer.st.isHostAccount(account.ID) {
		if !created {
			users, err := adminServer.st.GetUsers(account.ID)
			if err != nil {
				return "", err
			}
			agents, err := adminServer.st.GetAgents(account.ID)
			if err != nil {
				return "", err
			}
			if len(*users)+len(*agents) > 0 {
				return "", ErrHostAccountTaken
			}
		}
		if err := adminServer.st.PutOne(hostAccountPrefix+account.ID, hostAccountRecord{AccountID: account.ID, Name: name}); err != nil {
			return "", err
		}
		if adminServer.collectors != nil && !created {
			// On its own goroutine: AddAccount holds the collectors' lock
			// while it waits for serviceCredentialsMu, which is held here.
			go adminServer.collectors.RemoveAccount(account.ID)
		}
	}
	if created {
		adminServer.accountCreated(account)
		adminServer.Logger.InfoE().Str("accountID", account.ID).Str("account", name).Msg("host account created")
	} else {
		adminServer.auth.AddTrustedAccount(account.ID)
	}
	return account.ID, nil
}

// isHostAccount reports whether EnsureHostAccount keeps the account.
func (s *Store) isHostAccount(accountID string) bool {
	if accountID == "" {
		return false
	}
	var rec hostAccountRecord
	return s.GetOne(hostAccountPrefix+accountID, &rec) == nil && rec.AccountID == accountID
}

// hostAccountNamed is the account EnsureHostAccount keeps under a name, empty
// when it keeps none: names are not unique, so a name alone does not say
// which is the host's.
func (s *Store) hostAccountNamed(name string) (user.Account, error) {
	var recs []hostAccountRecord
	if err := s.Get(hostAccountPrefix, &recs); err != nil {
		return user.Account{}, err
	}
	for _, rec := range recs {
		if rec.Name != name {
			continue
		}
		exists, err := s.AccountExists(rec.AccountID)
		if err != nil {
			return user.Account{}, err
		}
		if exists {
			return s.GetAccountByID(rec.AccountID)
		}
	}
	return user.Account{}, nil
}
