package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
	"github.com/nats-io/nkeys"
)

// MaxIdentityNames bounds the id parameters of one GET
// /api/v1/identity-names.
const MaxIdentityNames = 500

// maxIdentityLength bounds an id that is looked up; a longer one is
// unknown.
const maxIdentityLength = 512

// IdentityNameView is one identity as GET /api/v1/identity-names answers
// it. Name, AccountID and AccountName are empty when unknown.
type IdentityNameView struct {
	// Identity is the id as asked: a user's store id {accountID}:{email},
	// or the NATS public key of a user, an agent or a service.
	Identity string `json:"identity"`
	// Kind is IdentityKindUser, IdentityKindAgent, IdentityKindService or
	// IdentityKindUnknown.
	Kind        string `json:"kind"`
	Name        string `json:"name,omitempty"`
	AccountID   string `json:"account_id,omitempty"`
	AccountName string `json:"account_name,omitempty"`
}

// GetIdentityNames serves GET /api/v1/identity-names?id=ID&id=ID...: the
// kind and display name of each identity, so a page can show a name
// where the stores keep a store id or a public key. Super admins only;
// identities of every account are answered. One to MaxIdentityNames ids;
// duplicates are answered once, in the order of first appearance. A
// malformed id or one found nowhere is unknown. The accounts are listed
// once per request, and an account's identities at most once each
// (Store.IdentitiesByPublicKey). The ids and names are never logged: the
// access log line names the path alone.
func (adminServer *AdminServer) GetIdentityNames(w http.ResponseWriter, r *http.Request) {
	logger.OmitQuery(r)
	asked := r.URL.Query()["id"]
	if len(asked) == 0 || len(asked) > MaxIdentityNames {
		http.Error(w, `{"status": "400", "message": "give 1 to `+strconv.Itoa(MaxIdentityNames)+` id parameters"}`, http.StatusBadRequest)
		return
	}
	seen := make(map[string]bool, len(asked))
	out := make([]IdentityNameView, 0, len(asked))
	for _, id := range asked {
		if !seen[id] {
			seen[id] = true
			out = append(out, IdentityNameView{Identity: id, Kind: IdentityKindUnknown})
		}
	}

	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		adminServer.Logger.ErrorE().Int("ids", len(out)).Msg("identity names: the accounts could not be listed")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	byID := make(map[string]user.Account, len(*accounts))
	for _, a := range *accounts {
		byID[a.ID] = a
	}
	failures := 0
	known := func(v *IdentityNameView, kind, name string, a user.Account) {
		v.Kind, v.Name, v.AccountID, v.AccountName = kind, name, a.ID, a.Name
	}

	// Users by store id, in their own account; the rest by public key.
	byKey := map[string]*IdentityNameView{}
	for i := range out {
		v := &out[i]
		id := v.Identity
		if len(id) > maxIdentityLength {
			continue
		}
		if accountID, email, ok := strings.Cut(id, ":"); ok {
			a, exists := byID[accountID]
			if !exists || email == "" {
				continue
			}
			u, err := adminServer.st.GetUserByID(accountID, id)
			switch {
			case err == nil && u.ID == id:
				known(v, IdentityKindUser, UserDisplayName(u), a)
			case err != nil && !errors.Is(err, badger.ErrKeyNotFound):
				failures++
			}
			continue
		}
		if nkeys.IsValidPublicUserKey(id) {
			byKey[id] = v
		}
	}
	for _, a := range *accounts {
		if len(byKey) == 0 {
			break
		}
		keys := make([]string, 0, len(byKey))
		for k := range byKey {
			keys = append(keys, k)
		}
		found, err := adminServer.st.IdentitiesByPublicKey(a.ID, keys)
		if err != nil {
			failures++
			continue
		}
		for k, f := range found {
			known(byKey[k], f.Kind, f.Name, a)
			delete(byKey, k)
		}
	}

	if failures > 0 {
		adminServer.Logger.WarnE().Int("ids", len(out)).Int("failures", failures).Msg("identity names: some lookups failed; those identities are answered unknown")
	} else {
		adminServer.Logger.DebugE().Int("ids", len(out)).Msg("identity names")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
