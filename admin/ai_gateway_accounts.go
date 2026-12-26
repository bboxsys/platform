package admin

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
)

// aiGatewayAccountsLife is how long the accounts AIGatewayAccountsKey
// names are used before they are looked up again: an account made or
// renamed counts within it.
const aiGatewayAccountsLife = 5 * time.Second

// aiGatewayAccounts says which accounts the entries of
// AIGatewayAccountsKey name (instance.ModelGateway.Accounts). Safe for
// concurrent use.
type aiGatewayAccounts struct {
	entries []string
	list    func() ([]accountRef, error)
	log     *logger.Logger
	now     func() time.Time

	mu      sync.Mutex
	offered map[string]bool
	expires time.Time
}

// aiGatewayAccountsPredicate is instance.ModelGateway.Accounts for the
// entries of AIGatewayAccountsKey: nil, every account, for "*" anywhere
// among them; the admin account alone for none; else the accounts they
// name now (resolveAIGatewayAccounts). It logs what it offers and warns of
// each entry that names no account yet.
func (adminServer *AdminServer) aiGatewayAccountsPredicate(entries []string) func(accountID string) bool {
	var named []string
	for _, e := range entries {
		if e = strings.TrimSpace(e); e != "" && !slices.Contains(named, e) {
			named = append(named, e)
		}
	}
	const offering = "ai: the remote model gateway is offered to"
	switch {
	case slices.Contains(named, "*"):
		adminServer.Logger.InfoE().Str("accounts", "*").Msg(offering + " every account")
		return nil
	case len(named) == 0:
		adminServer.Logger.InfoE().Str("accounts", "the admin account").Msg(offering + " the admin account")
		return func(accountID string) bool {
			return accountID != "" && accountID == adminServer.AdminAccountID()
		}
	}
	// An entry is the configuration's own words, where a key can be pasted.
	logged := make([]string, len(named))
	for i, e := range named {
		logged[i] = logger.RedactKeys(e)
	}
	adminServer.Logger.InfoE().Strs("accounts", logged).Msg(offering + " the accounts " + AIGatewayAccountsKey + " names")
	a := &aiGatewayAccounts{entries: named, list: adminServer.st.accountRefs, log: adminServer.Logger, now: time.Now}
	if accounts, err := a.list(); err != nil {
		a.failed(err)
	} else {
		_, unknown := resolveAIGatewayAccounts(named, accounts)
		for _, e := range unknown {
			adminServer.Logger.WarnE().Str("entry", logger.RedactKeys(e)).Msg("ai: an entry of " + AIGatewayAccountsKey + " names no account, by id or by name; it offers the model gateway to nobody until one has it")
		}
	}
	return a.offers
}

// offers reports whether an entry names the account now. When the accounts
// cannot be read it is refused: the gateway's key is not spent on a guess.
func (a *aiGatewayAccounts) offers(accountID string) bool {
	if accountID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at := a.now(); !at.Before(a.expires) {
		accounts, err := a.list()
		if err != nil {
			a.failed(err)
			return false
		}
		a.offered, _ = resolveAIGatewayAccounts(a.entries, accounts)
		a.expires = at.Add(aiGatewayAccountsLife)
	}
	return a.offered[accountID]
}

func (a *aiGatewayAccounts) failed(err error) {
	a.log.ErrorE().Err(err).Msg("ai: the accounts cannot be read; the remote model gateway is offered to none of those " + AIGatewayAccountsKey + " names")
}

// resolveAIGatewayAccounts answers the ids of the accounts the entries
// name, and the entries that name none. An entry that is an account's id
// means that account alone, whatever another one is called. Names are not
// unique, and where self-service accounts are on anybody picks one: a name
// means the oldest account that has it, so a later one of the same name
// does not get the gateway.
func resolveAIGatewayAccounts(entries []string, accounts []accountRef) (offered map[string]bool, unknown []string) {
	ids := make(map[string]bool, len(accounts))
	oldest := make(map[string]accountRef, len(accounts))
	for _, a := range accounts {
		ids[a.ID] = true
		if o, ok := oldest[a.Name]; !ok || a.CreatedAt.Before(o.CreatedAt) {
			oldest[a.Name] = a
		}
	}
	offered = map[string]bool{}
	for _, e := range entries {
		if ids[e] {
			offered[e] = true
		} else if a, ok := oldest[e]; ok {
			offered[a.ID] = true
		} else {
			unknown = append(unknown, e)
		}
	}
	return offered, unknown
}
