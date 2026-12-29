package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/natsapi"
	"github.com/gorilla/mux"
)

// The upstreams' keys for a model gateway in another process, the holder of
// gateway.keys (docs/INSTALLATION.md): GatewayKeyVault as two routes over
// the ai_upstream credentials of the admin account, and nothing else of the
// vault. Each request is one audit record and one log line, whatever came
// of it; neither, and no error, holds a key.

const (
	// maxUpstreamKeyBytes bounds a key the PUT takes, as a secret's value.
	maxUpstreamKeyBytes = maxSecretValueBytes
	// maxUpstreamKeyBody bounds its body: every byte of a key may be an
	// escape of six.
	maxUpstreamKeyBody = 6*maxUpstreamKeyBytes + 1024
	// upstreamKeyTimeout bounds the mint of a key that is one (OIDC).
	upstreamKeyTimeout = 30 * time.Second
	// upstreamKeyAuditPrefix begins the name an upstream's key has in the
	// vault's audit (GET /api/v1/secrets/upstream-key.{name}/audit). A
	// secret is a DNS label, so none has such a name.
	upstreamKeyAuditPrefix = "upstream-key."
)

// What an audit record of an upstream's key says was done, beside
// SecretActionRead, and what came of it, beside SecretOutcomeOK,
// SecretOutcomeDenied and SecretOutcomeNotFound.
const (
	upstreamKeyActionImport      = "import"
	upstreamKeyOutcomeType       = "not_an_upstream_key"
	upstreamKeyOutcomeFailed     = "failed"
	upstreamKeyOutcomeValue      = "refused"
	upstreamKeyOutcomeUnrecorded = "not_recorded"
)

// upstreamKeys is what the routes of the upstreams' keys keep between two
// requests: one vault, whose minted keys are shared by them.
type upstreamKeys struct {
	mu    sync.Mutex
	vault *GatewayKeyVault
}

// upstreamVault is the vault of the two routes.
func (adminServer *AdminServer) upstreamVault() *GatewayKeyVault {
	u := &adminServer.upstreams
	u.mu.Lock()
	defer u.mu.Unlock()
	if account := adminServer.AdminAccountID(); u.vault == nil || u.vault.accountID != account {
		u.vault = NewGatewayKeyVault(adminServer.st, account)
	}
	return u.vault
}

// GetUpstreamKey serves GET /api/v1/ai/upstream-keys/{name} for the holders
// of gateway.keys: the key of an ai_upstream credential of the admin
// account, and nothing else of the vault. A key whose read cannot be
// recorded is not answered.
func (adminServer *AdminServer) GetUpstreamKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := mux.Vars(r)["name"]
	answer := adminServer.upstreamKeyAnswer(w, r, name, SecretActionRead)
	if answer == nil {
		return
	}
	// The mint of a key goes to its end when the gateway stops waiting: a
	// refresh token the provider has replaced must be stored.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), upstreamKeyTimeout)
	defer cancel()
	key, expires, err := adminServer.upstreamVault().KeyUntil(ctx, name)
	if err != nil {
		answer(err)
		return
	}
	if answer(nil) {
		writeJSONBody(w, http.StatusOK, client.UpstreamKey{Name: name, Key: key, ExpiresAt: expires})
	}
}

// PutUpstreamKey serves PUT /api/v1/ai/upstream-keys/{name} for the holders
// of gateway.keys: GatewayKeyVault.Import.
func (adminServer *AdminServer) PutUpstreamKey(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["name"]
	answer := adminServer.upstreamKeyAnswer(w, r, name, upstreamKeyActionImport)
	if answer == nil {
		return
	}
	var in client.UpstreamKeyInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxUpstreamKeyBody)).Decode(&in); err != nil || in.Key == "" || len(in.Key) > maxUpstreamKeyBytes {
		answer(errUpstreamKeyValue)
		return
	}
	if err := adminServer.upstreamVault().Import(r.Context(), name, in.Key); err != nil {
		answer(err)
		return
	}
	if answer(nil) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// errUpstreamKeyValue is a PUT without a key that can be stored.
var errUpstreamKeyValue = errors.New("the body is {\"key\"}, a key of 1 byte to 64 KiB")

// upstreamKeyAnswer begins a request: the function it returns records and
// logs what came of it, once, and answers every error. It reports whether
// the caller's own answer may follow: not after an error, nor when the
// request could not be recorded. It is nil once the request is refused
// already: one that came over NATS, where the answer would be a message of
// the account.
func (adminServer *AdminServer) upstreamKeyAnswer(w http.ResponseWriter, r *http.Request, name, action string) func(error) bool {
	c, transport := adminServer.callerOf(r), requestTransport(r)
	if !ValidateAPITokenName(name) {
		name = "(not a credential name)"
	}
	record := func(outcome string) bool {
		err := adminServer.auditUpstreamKey(c, name, action, outcome, transport)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("credential", name).Str("action", action).Msg("upstream key: the audit could not be written")
			writeErrorJSON(w, http.StatusInternalServerError, "the request could not be recorded")
		}
		return err == nil
	}
	if transport == natsapi.TransportNATS {
		if record(SecretOutcomeDenied) {
			writeErrorJSON(w, http.StatusForbidden, "an upstream's key is asked for over HTTPS")
		}
		return nil
	}
	return func(err error) bool {
		switch {
		case err == nil:
			return record(SecretOutcomeOK)
		case errors.Is(err, errUpstreamKeyValue):
			if record(upstreamKeyOutcomeValue) {
				writeErrorJSON(w, http.StatusBadRequest, err.Error())
			}
		case errors.Is(err, gateway.ErrNoKey), errors.Is(err, ErrInvalidAPITokenName):
			if record(SecretOutcomeNotFound) {
				writeErrorJSON(w, http.StatusNotFound, "no key")
			}
		case errors.Is(err, gateway.ErrKeyType):
			if record(upstreamKeyOutcomeType) {
				writeErrorJSON(w, http.StatusConflict, "not an upstream key")
			}
		default:
			if record(upstreamKeyOutcomeFailed) {
				w.Header().Set("Retry-After", client.UnavailableRetryAfter)
				writeErrorJSON(w, http.StatusServiceUnavailable, "the vault cannot answer now")
			}
		}
		return false
	}
}

// auditUpstreamKey writes the audit record and the log line of one request.
// The line of one that could not be recorded says so in place of its outcome.
func (adminServer *AdminServer) auditUpstreamKey(c idCaller, name, action, outcome, transport string) error {
	at := time.Now().UTC()
	a := AuditRecord{At: at, Identity: c.ID, IdentityName: c.Name, Action: action, Secret: upstreamKeyAuditPrefix + name, Transport: transport, Outcome: outcome}
	key := fmt.Sprintf("%s:%019d:%s", a.Secret, math.MaxInt64-at.UnixNano(), randomHex(4))
	err := adminServer.st.PutScopedWithTTL(adminServer.AdminAccountID(), secretAuditPrefix, key, a, SecretAuditRetention)
	if err != nil {
		outcome = upstreamKeyOutcomeUnrecorded
	}
	adminServer.Logger.InfoE().Str("caller", c.ID).Str("credential", name).Str("action", action).Str("outcome", outcome).Msg("upstream key")
	return err
}
