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

// checkTarget checks the scope and that it has the ids it takes, and no
// other.
func checkTarget(scope, accountID, userID string) error {
	var account, user bool
	switch scope {
	case ScopeDefaultAccount, ScopeDefaultUser:
	case ScopeAccount:
		account = true
	case ScopeUser:
		account, user = true, true
	default:
		return invalid("scope", "must be default_account, default_user, account or user")
	}
	for _, f := range []struct {
		name, id string
		takes    bool
	}{{"account_id", accountID, account}, {"user_id", userID, user}} {
		if !f.takes {
			if f.id != "" {
				return invalid(f.name, "must be empty for the scope "+scope)
			}
			continue
		}
		if err := checkID(f.name, f.id, maxID); err != nil {
			return err
		}
	}
	return nil
}

// SetLimit stores a limit, in place of the one of the same scope, account
// and user. A budget with no amount set is stored as it is: for an
// account or a user it means no limit at all, whatever the default says.
// It answers an error that wraps ErrInvalid for a limit that cannot be
// stored.
func (b *Budgets) SetLimit(l Limit) error {
	if err := checkTarget(l.Scope, l.AccountID, l.UserID); err != nil {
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
	return b.update(func(tx *store.Tx) error {
		return tx.PutJSON(limitKey(l.Scope, l.AccountID, l.UserID), l)
	})
}

// DeleteLimit removes a stored limit, so that the default applies again;
// it reports whether there was one.
func (b *Budgets) DeleteLimit(scope, accountID, userID string) (bool, error) {
	if err := checkTarget(scope, accountID, userID); err != nil {
		return false, err
	}
	key := limitKey(scope, accountID, userID)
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
// id, each followed by its users by id.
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
	// the users'; an account's own limit has no user and sorts before its
	// users'.
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.AccountID != y.AccountID {
			return x.AccountID < y.AccountID
		}
		if x.UserID != y.UserID {
			return x.UserID < y.UserID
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
// budget apart.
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
	err = b.opts.Store.View(func(tx *store.Tx) error {
		e, err = effectiveIn(tx, accountID, userID)
		return err
	})
	return e, err
}

// effectiveIn resolves the budget of an account (userID empty) or of a
// user: its own limit as a whole, amounts or not, else the default. A
// default with no amount set holds nobody and is no source, as in the
// gateway.
func effectiveIn(tx *store.Tx, accountID, userID string) (Effective, error) {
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
