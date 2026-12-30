package admin

import (
	"errors"
	"slices"

	"github.com/bboxsys/platform/user"
)

// The accounts the platform and its host find by a name: NATS's own, the
// nodes', the admin account, and each ServiceCredentials names. Names are not
// unique, so a name is asked for once: from then on a record says which
// account is meant (docs/INSTALLATION.md, section 2).

const (
	// namedAccountPrefix + name is the record of the account found by name.
	namedAccountPrefix = "namedaccount:"

	// systemAccountName is the account NATS keeps for itself.
	systemAccountName = "SYS"
	// FleetAccountName is the account a fleet member's link binds (package
	// fleet).
	FleetAccountName = "fleet-link"
)

// platformAccountNames are the names no person gives an account: the platform
// makes the accounts itself, some only once a feature is turned on.
var platformAccountNames = []string{systemAccountName, NodesAccountName, FleetAccountName}

// ErrAccountNameReserved is returned when an account is to be made under the
// name of one the platform or its host finds by that name.
var ErrAccountNameReserved = errors.New("admin: the name is reserved: an account of the platform or of its host has it")

// errAccountNameReserved is what a person is told.
const errAccountNameReserved = "the account name is reserved: choose another"

type namedAccountRecord struct {
	Name      string `json:"name"`
	AccountID string `json:"account_id"`
}

// GetAccountByName finds an account by its name, zero when none has it. Names
// are not unique. Of several it is the one on record as the name's: the one
// the platform or its host found before, the account the host keeps
// (EnsureHostAccount), or the admin account. Without a record it is the one
// that was made first.
func (s *Store) GetAccountByName(name string) (user.Account, error) {
	id, err := s.accountNamed(name)
	if err != nil || id == "" {
		return user.Account{}, err
	}
	return s.GetAccountByID(id)
}

// accountNamed is GetAccountByName's choice, "" for none.
func (s *Store) accountNamed(name string) (string, error) {
	if id, err := s.accountOnRecordAs(name); err != nil || id != "" {
		return id, err
	}
	named, err := s.accountsNamed(name)
	if err != nil || len(named) == 0 {
		return "", err
	}
	return named[0], nil
}

// accountOnRecordAs is the account a record says the name is, "" for none and
// for one that is deleted.
func (s *Store) accountOnRecordAs(name string) (string, error) {
	var rec namedAccountRecord
	if err := s.GetOne(namedAccountPrefix+name, &rec); err != nil && !notOnRecord(err) {
		return "", err
	}
	if rec.Name == name {
		if exists, err := s.AccountExists(rec.AccountID); err != nil {
			return "", err
		} else if exists {
			return rec.AccountID, nil
		}
	}
	host, err := s.hostAccountNamed(name)
	if err != nil || host.ID != "" {
		return host.ID, err
	}
	init, err := s.GetInitializerData()
	if err != nil {
		if notOnRecord(err) { // the first start, before its end
			return "", nil
		}
		return "", err
	}
	admin, err := s.GetAccountByID(init.AdminAccountID)
	if err != nil && !notOnRecord(err) {
		return "", err
	}
	if err == nil && admin.Name == name {
		return admin.ID, nil
	}
	return "", nil
}

// accountsNamed lists the ids of the accounts of a name, the one made first
// at the front. It reads what is stored in clear: an account whose sealed
// fields do not open is among them, so that no other is taken for it.
func (s *Store) accountsNamed(name string) ([]string, error) {
	all, err := s.accountRefs()
	if err != nil {
		return nil, err
	}
	found := slices.DeleteFunc(all, func(a accountRef) bool { return a.Name != name })
	// Stable: of two of one time the first in the store's order, which is
	// the one every version took.
	slices.SortStableFunc(found, func(a, b accountRef) int { return a.CreatedAt.Compare(b.CreatedAt) })
	ids := make([]string, 0, len(found))
	for _, a := range found {
		ids = append(ids, a.ID)
	}
	return ids, nil
}

// keepNamedAccount puts on record that the account is the one of the name.
func (s *Store) keepNamedAccount(name, accountID string) error {
	var rec namedAccountRecord
	if err := s.GetOne(namedAccountPrefix+name, &rec); err == nil && rec.AccountID == accountID && rec.Name == name {
		return nil
	}
	return s.PutOne(namedAccountPrefix+name, namedAccountRecord{Name: name, AccountID: accountID})
}

// accountNameTaken reports whether a new account may not have the name: one
// the platform or its host finds by it is there. Before any of them was, the
// first account of a name of the platform's is the platform's to make.
func (s *Store) accountNameTaken(name string) (bool, error) {
	if slices.Contains(platformAccountNames, name) {
		named, err := s.accountsNamed(name)
		return len(named) > 0, err
	}
	id, err := s.accountOnRecordAs(name)
	return id != "", err
}

// ReserveAccountNames names the accounts the host makes itself, some only once
// a feature of its own is turned on: from then on no person gives a new
// account such a name, before the host has made its own too
// (ErrAccountNameReserved). The host's own calls (EnsureHostAccount,
// ServiceCredentials, NewServiceSession) make the account as before, and an
// account that has the name already stays as it is. Nothing is stored: call it
// at every start, before the admin server listens. Names add up over calls.
func (adminServer *AdminServer) ReserveAccountNames(names ...string) {
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	for _, name := range names {
		if name != "" {
			adminServer.hostAccountNames = append(adminServer.hostAccountNames, name)
		}
	}
}

// newPersonsAccount makes an account a person asked for. It has no name of
// the platform's and none the host reserves, one no account has yet included.
func (adminServer *AdminServer) newPersonsAccount(config user.AccountConfig) (user.Account, error) {
	// Not beside a host that finds or makes the account of the name.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	if slices.Contains(platformAccountNames, config.Name) || slices.Contains(adminServer.hostAccountNames, config.Name) {
		return user.Account{}, ErrAccountNameReserved
	}
	return adminServer.st.NewAccount(config)
}

// findNamedAccount is GetAccountByName for an account the platform or its host
// goes on with: which one it is stays on record. Where others have the name it
// says so, once in the life of the process. The caller holds
// serviceCredentialsMu, or is the start.
func (adminServer *AdminServer) findNamedAccount(name string) (user.Account, error) {
	account, err := adminServer.st.GetAccountByName(name)
	if err != nil || account.ID == "" {
		return account, err
	}
	if err := adminServer.st.keepNamedAccount(name, account.ID); err != nil {
		return user.Account{}, err
	}
	if _, told := adminServer.namesakesTold.LoadOrStore(name, true); !told {
		if named, err := adminServer.st.accountsNamed(name); err == nil && len(named) > 1 {
			adminServer.Logger.WarnE().Str("account", name).Msg("accounts: more than one account has this name; the one on record as the platform's or the host's is used, and the others are not")
		}
	}
	return account, nil
}

// settleSystemAccount finds the system account at a start and keeps it on
// record. One that was given JetStream while another of its name was taken for
// it is signed again without: NATS refuses JetStream there.
func (adminServer *AdminServer) settleSystemAccount() {
	account, err := adminServer.findNamedAccount(systemAccountName)
	if err == nil && account.ID != "" {
		_, err = adminServer.withoutJetStream(&account)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("initialize: error settling the system account")
	}
}
