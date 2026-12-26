package budget

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

const (
	// maxID bounds an id of a limit, in bytes.
	maxID = 256
	// maxSetBy bounds Limit.SetBy, in bytes: an administrator's identity
	// can be an account id and a long email.
	maxSetBy = 512
	// maxGroup bounds a group's name, in bytes.
	maxGroup = 128
)

// invalid is an ErrInvalid that names the field at fault, never its value.
func invalid(field, problem string) error {
	return fmt.Errorf("%w: %s %s", ErrInvalid, field, problem)
}

func checkID(field, id string, most int) error {
	switch {
	case id == "":
		return invalid(field, "is required")
	case len(id) > most:
		return invalid(field, fmt.Sprintf("is longer than %d bytes", most))
	case !utf8.ValidString(id) || strings.TrimSpace(id) != id ||
		strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsPrint(r) }):
		return invalid(field, "has characters an id cannot have")
	}
	return nil
}

// checkTarget checks the scope and that it has the ids and the group it
// takes, and no other.
func checkTarget(scope, accountID, userID, group string) error {
	var account, user, named bool
	switch scope {
	case ScopeDefaultAccount, ScopeDefaultUser:
	case ScopeAccount:
		account = true
	case ScopeUser:
		account, user = true, true
	case ScopeGroup:
		account, named = true, true
	default:
		return invalid("scope", "must be default_account, default_user, account, group or user")
	}
	for _, f := range []struct {
		name, id string
		takes    bool
		most     int
	}{
		{"account_id", accountID, account, maxID},
		{"user_id", userID, user, maxID},
		{"group", group, named, maxGroup},
	} {
		if !f.takes {
			if f.id != "" {
				return invalid(f.name, "must be empty for the scope "+scope)
			}
			continue
		}
		if err := checkID(f.name, f.id, f.most); err != nil {
			return err
		}
	}
	return nil
}

// SetLimit stores a limit, in place of the one of the same scope, account,
// user and group. A budget with no amount set is stored as it is: for an
// account or a user it means no limit at all, whatever the default says,
// and for a group the same for each member without a limit of their own.
// It answers an error that wraps ErrInvalid for a limit that cannot be
// stored.
func (b *Budgets) SetLimit(l Limit) error {
	if err := checkTarget(l.Scope, l.AccountID, l.UserID, l.Group); err != nil {
		return err
	}
	clean, err := l.Budget.normal()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	l.Budget = clean
	if l.SetBy != "" {
		if err := checkID("set_by", l.SetBy, maxSetBy); err != nil {
			return err
		}
	}
	at := b.now()
	if l.SetAt != "" {
		if at, err = time.Parse(time.RFC3339, l.SetAt); err != nil {
			return invalid("set_at", "must be an RFC 3339 time")
		}
	}
	l.SetAt = at.UTC().Format(time.RFC3339)
	key := limitKey(l.Scope, l.AccountID, l.UserID)
	if l.Scope == ScopeGroup {
		key = groupLimitKey(l.AccountID, l.Group)
	}
	return b.update(func(tx *store.Tx) error { return tx.PutJSON(key, l) })
}

// DeleteLimit removes a stored limit, so that the default applies again;
// it reports whether there was one. It does not take ScopeGroup:
// DeleteGroupLimit removes a group's.
func (b *Budgets) DeleteLimit(scope, accountID, userID string) (bool, error) {
	if scope == ScopeGroup {
		return false, invalid("scope", "group is removed with DeleteGroupLimit")
	}
	if err := checkTarget(scope, accountID, userID, ""); err != nil {
		return false, err
	}
	return b.deleteKey(limitKey(scope, accountID, userID))
}

// deleteKey removes one stored limit and reports whether there was one.
func (b *Budgets) deleteKey(key string) (bool, error) {
	var found bool
	err := b.update(func(tx *store.Tx) error {
		var err error
		if found, err = tx.Has(key); err != nil || !found {
			return err
		}
		return tx.Delete(key)
	})
	return found && err == nil, err
}

// Limits lists every stored limit: the defaults first, then accounts by
// id, each followed by its groups by name and then its users by id.
func (b *Budgets) Limits() ([]Limit, error) {
	var out []Limit
	err := b.opts.Store.View(func(tx *store.Tx) error {
		var err error
		out, err = scanLimits(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	// The defaults have no account and sort first, the accounts' before
	// the users'. Within an account its own limit has neither user nor
	// group, and a group's has no user.
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.AccountID != y.AccountID {
			return x.AccountID < y.AccountID
		}
		if x.UserID != y.UserID {
			return x.UserID < y.UserID
		}
		if x.Group != y.Group {
			return x.Group < y.Group
		}
		return x.Scope < y.Scope
	})
	return out, nil
}

// scanLimits reads every stored limit, in no order a caller should use.
func scanLimits(tx *store.Tx) ([]Limit, error) {
	out := []Limit{}
	err := tx.Scan(store.ScanOptions{Prefix: limitPrefix}, func(key string, value []byte) error {
		var l Limit
		if err := json.Unmarshal(value, &l); err != nil {
			return fmt.Errorf("budget: the limit %s cannot be read: %w", key, err)
		}
		out = append(out, l)
		return nil
	})
	return out, err
}

// EffectiveAccount is the budget that holds an account now.
func (b *Budgets) EffectiveAccount(accountID string) (Effective, error) {
	return b.effective(accountID, "")
}

// EffectiveUser is the budget that holds a user now, the account's
// budget apart: their own limit, the allowance of one of their groups, or
// the default (groups.go).
func (b *Budgets) EffectiveUser(accountID, userID string) (Effective, error) {
	if userID == "" {
		return Effective{}, nil
	}
	return b.effective(accountID, userID)
}

func (b *Budgets) effective(accountID, userID string) (e Effective, err error) {
	if accountID == "" {
		return Effective{}, nil
	}
	var groups []string
	if userID != "" {
		if groups, err = b.GroupsOf(accountID, userID); err != nil {
			return Effective{}, err
		}
	}
	err = b.opts.Store.View(func(tx *store.Tx) error {
		e, err = effectiveIn(tx, accountID, userID, groups)
		return err
	})
	return e, err
}

// effectiveIn resolves the budget of an account (userID empty) or of a
// user, and is the only place that does: its own limit as a whole,
// amounts or not, else, for a user, the most generous allowance of
// groups, else the default. A default with no amount set holds nobody and
// is no source, as in the gateway. groups is what GroupsOf answered
// before the transaction, and means nothing for an account.
func effectiveIn(tx *store.Tx, accountID, userID string, groups []string) (Effective, error) {
	scope, def := ScopeUser, ScopeDefaultUser
	if userID == "" {
		scope, def = ScopeAccount, ScopeDefaultAccount
	}
	l, found, err := readLimit(tx, limitKey(scope, accountID, userID))
	if err != nil {
		return Effective{}, err
	}
	if found {
		return Effective{Budget: l.Budget, Source: scope}, nil
	}
	if userID != "" {
		if e, found, err := allowanceIn(tx, accountID, groups); err != nil || found {
			return e, err
		}
	}
	if l, found, err = readLimit(tx, limitKey(def, "", "")); err != nil || !found {
		return Effective{}, err
	}
	daily, monthly, err := l.Budget.micros()
	if err != nil || (daily == 0 && monthly == 0) {
		return Effective{}, err
	}
	return Effective{Budget: l.Budget, Source: def}, nil
}

func readLimit(tx *store.Tx, key string) (l Limit, found bool, err error) {
	err = tx.GetJSON(key, &l)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return Limit{}, false, nil
	}
	if err != nil {
		return Limit{}, false, fmt.Errorf("budget: the limit %s cannot be read: %w", key, err)
	}
	return l, true, nil
}
