package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// accountClaimsUpdateSubject is where a NATS server in operator mode with a
// URL account resolver takes a new JWT for an account it has already
// loaded. Only a connection in the system account reaches it.
const accountClaimsUpdateSubject = "$SYS.REQ.ACCOUNT.%s.CLAIMS.UPDATE"

// accountClaimsUpdateTimeout bounds the wait for a server's answer to one
// claims update.
const accountClaimsUpdateTimeout = 5 * time.Second

// migrateAccountsJetStream signs again, with JetStream limits, the accounts
// stored before the admin issued them, and remembers them for
// PushAccountClaims. It runs on every start and changes nothing once every
// account has limits. Errors are logged: an account left without limits
// only lacks JetStream.
func (adminServer *AdminServer) migrateAccountsJetStream() {
	systemAccountID, err := adminServer.GetSysAccountID()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("jetstream migration: error getting system account")
		return
	}
	changed, err := adminServer.st.EnableAccountsJetStream(adminServer.OperatorID(), systemAccountID)
	for _, account := range changed {
		adminServer.Logger.InfoE().Str("accountID", account.ID).Str("account", account.Name).Msg("jetstream migration: account signed again with JetStream limits")
	}
	if len(changed) > 0 {
		adminServer.claimUpdatesMu.Lock()
		for _, account := range changed {
			adminServer.claimUpdates = append(adminServer.claimUpdates, account.ID)
		}
		adminServer.claimUpdatesMu.Unlock()
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("jetstream migration: error signing account")
	}
}

// claimUpdateResponse is the part of a NATS server's answer to a claims
// update that tells success from failure.
type claimUpdateResponse struct {
	Error *struct {
		Description string `json:"description"`
	} `json:"error,omitempty"`
}

// PushAccountClaims sends the JWT of every account signed again at start
// (migrateAccountsJetStream) to the NATS servers over nc, which must be a
// connection in the system account. A server that has already loaded such
// an account keeps its old JWT, without JetStream, until it hears of the
// new one; a server that has not loaded it fetches the new one from the
// resolver and skips the update. StartCollectors calls it on its system
// account connection. Accounts whose update fails stay pending for the next
// call.
func (adminServer *AdminServer) PushAccountClaims(nc *nats.Conn) error {
	if nc == nil {
		return errors.New("push account claims: no connection")
	}
	adminServer.claimUpdatesMu.Lock()
	defer adminServer.claimUpdatesMu.Unlock()
	var errs []error
	pending := adminServer.claimUpdates[:0]
	for _, accountID := range adminServer.claimUpdates {
		if err := pushAccountClaims(nc, adminServer.st, accountID); err != nil {
			errs = append(errs, err)
			pending = append(pending, accountID)
			continue
		}
		adminServer.Logger.InfoE().Str("accountID", accountID).Msg("jetstream migration: account JWT pushed to the controller")
	}
	adminServer.claimUpdates = pending
	return errors.Join(errs...)
}

func pushAccountClaims(nc *nats.Conn, st *Store, accountID string) error {
	account, err := st.GetAccountByID(accountID)
	if err != nil {
		return fmt.Errorf("account %s: %w", accountID, err)
	}
	msg, err := nc.Request(fmt.Sprintf(accountClaimsUpdateSubject, accountID), []byte(account.Token), accountClaimsUpdateTimeout)
	if err != nil {
		return fmt.Errorf("account %s: %w", accountID, err)
	}
	var resp claimUpdateResponse
	if err := json.Unmarshal(msg.Data, &resp); err != nil {
		return fmt.Errorf("account %s: %w", accountID, err)
	}
	if resp.Error != nil {
		return fmt.Errorf("account %s: %s", accountID, resp.Error.Description)
	}
	return nil
}
