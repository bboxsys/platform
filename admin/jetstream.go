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

// PushAccountClaims sends the JWT of every queued account (signed again
// at start by migrateAccountsJetStream, or changed since and not yet
// taken: pushAccountNow) to the NATS servers over nc, which must be a
// connection in the system account. A server that has already loaded such
// an account keeps its old JWT, without JetStream, until it hears of the
// new one; a server that has not loaded it fetches the new one from the
// resolver and skips the update. StartCollectors calls it on its system
// account connection, and the collectors call it again while any account
// stays queued (retryClaims). Accounts whose update fails stay pending for
// the next call. A process without collectors has the admin push them on a
// connection of its own: StartClaimsPush.
func (adminServer *AdminServer) PushAccountClaims(nc *nats.Conn) error {
	if nc == nil {
		return errors.New("push account claims: no connection")
	}
	adminServer.claimUpdatesMu.Lock()
	defer adminServer.claimUpdatesMu.Unlock()
	var errs []error
	pending := adminServer.claimUpdates[:0]
	for _, accountID := range adminServer.claimUpdates {
		var err error
		if token, deleted := adminServer.deletedClaims[accountID]; deleted {
			err = pushClaimsToken(nc, accountID, token)
			if err == nil {
				delete(adminServer.deletedClaims, accountID)
			}
		} else {
			err = pushAccountClaims(nc, adminServer.st, accountID)
		}
		if err != nil {
			errs = append(errs, err)
			pending = append(pending, accountID)
			continue
		}
		adminServer.Logger.InfoE().Str("accountID", accountID).Msg("account JWT pushed to the controller")
	}
	adminServer.claimUpdates = pending
	return errors.Join(errs...)
}

// claimsRetryPoll is how often the collectors look at the queue of
// account JWTs the controller has not taken, and claimsRetryEvery how
// often they push it again while the system connection stays up.
var (
	claimsRetryPoll  = 2 * time.Second
	claimsRetryEvery = time.Minute
)

// claimsRetry is what the retry remembers between looks.
type claimsRetry struct {
	connected bool      // the system connection was up at the last look
	last      time.Time // the last push
}

// retryClaims pushes the queued account JWTs again when the system
// connection has come back since the last look, and every
// claimsRetryEvery while it is up: a revocation that could not be pushed
// (pushAccountNow) reaches the controller without a restart.
func (col *Collectors) retryClaims(r *claimsRetry, now time.Time) {
	adminServer := col.adminServer
	var nc *nats.Conn
	if sys, err := adminServer.GetSysAccountID(); err == nil && sys != "" {
		nc = col.Conn(sys)
	}
	adminServer.retryClaimsOn(r, nc, now)
}

// retryClaimsOn is the retry of the queue over nc, a system-account
// connection or nil: the collectors' (retryClaims) or the admin's own
// (StartClaimsPush).
func (adminServer *AdminServer) retryClaimsOn(r *claimsRetry, nc *nats.Conn, now time.Time) {
	connected := nc != nil && nc.IsConnected()
	back := connected && !r.connected
	r.connected = connected
	adminServer.claimUpdatesMu.Lock()
	queued := len(adminServer.claimUpdates)
	adminServer.claimUpdatesMu.Unlock()
	if queued == 0 || !connected {
		return
	}
	if !back && now.Sub(r.last) < claimsRetryEvery {
		return
	}
	r.last = now
	if err := adminServer.PushAccountClaims(nc); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("pushing queued account claims failed; they stay queued")
	}
}

// retryClaimsLoop runs retryClaims until stop closes.
func (col *Collectors) retryClaimsLoop(stop <-chan struct{}) {
	t := time.NewTicker(claimsRetryPoll)
	defer t.Stop()
	var r claimsRetry
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			col.retryClaims(&r, now)
		}
	}
}

func pushAccountClaims(nc *nats.Conn, st *Store, accountID string) error {
	account, err := st.GetAccountByID(accountID)
	if err != nil {
		return fmt.Errorf("account %s: %w", accountID, err)
	}
	return pushClaimsToken(nc, accountID, account.Token)
}

// pushClaimsToken sends an account JWT to the NATS servers.
func pushClaimsToken(nc *nats.Conn, accountID, token string) error {
	msg, err := nc.Request(fmt.Sprintf(accountClaimsUpdateSubject, accountID), []byte(token), accountClaimsUpdateTimeout)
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
