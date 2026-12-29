package admin

import (
	"errors"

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

type hostAccountRecord struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
}

// EnsureHostAccount answers the id of the account of that name, made on
// first use, and keeps it for the host's own services: no user and no agent
// is made in it, by any route or method, and it is not deleted. An account
// that has the name already becomes the host's, with what is in it: choose a
// name nobody gives an account. It has JetStream as every account does. Call
// it at every start, once the admin server is ready and before a session
// (NewServiceSessionByID) or a process (SetServiceProcesses) names it.
func (adminServer *AdminServer) EnsureHostAccount(name, description string) (string, error) {
	if name == "" || name == systemAccountName || name == NodesAccountName {
		return "", errors.New("admin: host account: the name is the platform's or empty")
	}
	// Serialized with ServiceCredentials, which makes accounts by name too.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	account, err := adminServer.st.GetAccountByName(name)
	if err != nil {
		return "", err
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
		if err := adminServer.st.PutOne(hostAccountPrefix+account.ID, hostAccountRecord{AccountID: account.ID, Name: name}); err != nil {
			return "", err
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
