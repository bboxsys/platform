package budget

import (
	"fmt"
	"math"
	"strings"

	"github.com/bboxsys/store"
)

// The budget that holds a user, the account's apart, is resolved in three
// steps, in effectiveIn alone:
//
//  1. the user's own limit (ScopeUser), when one is stored;
//  2. else the allowance of one of the user's groups (ScopeGroup): among
//     the groups Options.Groups answers for the user that have a limit in
//     the user's account, the most generous one, taken whole. A limit with
//     no amount at all is the most generous (it exempts); otherwise the
//     larger daily amount wins, no daily amount counting as the largest,
//     then the larger monthly amount the same way, then the group's name.
//     Effective.Source is ScopeGroup and Effective.Group the group;
//  3. else the default for users (ScopeDefaultUser).
//
// A group's limit is an allowance for each member, never a pool: every
// member is held to the amounts against their own spend. A user in no
// group, or whose groups have no limit, falls to step 3. SetLimit takes a
// ScopeGroup limit with AccountID and Group set and UserID empty; a group
// name is 1 to 128 bytes of printable UTF-8 without leading or trailing
// space. Limits lists an account's groups after the account's own limit
// and before its users, by name.

// DeleteGroupLimit removes the allowance of a group in an account, so that
// its members fall to their other groups' or to the default for users; it
// reports whether there was one. DeleteLimit does not take a group.
func (b *Budgets) DeleteGroupLimit(accountID, group string) (bool, error) {
	if err := checkTarget(ScopeGroup, accountID, "", group); err != nil {
		return false, err
	}
	return b.deleteKey(groupLimitKey(accountID, group))
}

// GroupsOf answers the groups Options.Groups gives for a user, or none
// when it is nil. Every decision about a user asks it once, before its
// transaction: the host's callback may read a store of its own.
func (b *Budgets) GroupsOf(accountID, userID string) ([]string, error) {
	if b.opts.Groups == nil {
		return nil, nil
	}
	groups, err := b.opts.Groups(accountID, userID)
	if err != nil {
		return nil, fmt.Errorf("budget: reading the user's groups: %w", err)
	}
	return groups, nil
}

// allowanceIn is step 2: the most generous allowance among groups in an
// account, and whether any of them has one. Names are trimmed and matched
// exactly; one no limit can have is passed over.
func allowanceIn(tx *store.Tx, accountID string, groups []string) (best Effective, found bool, err error) {
	var bestDaily, bestMonthly int64
	for _, group := range groups {
		group = strings.TrimSpace(group)
		if checkID("group", group, maxGroup) != nil {
			continue
		}
		l, ok, err := readLimit(tx, groupLimitKey(accountID, group))
		if err != nil {
			return Effective{}, false, err
		}
		if !ok {
			continue
		}
		daily, monthly, err := l.Budget.micros()
		if err != nil {
			return Effective{}, false, err
		}
		// No amount counts as more than any, so a limit without either
		// comes first by the same comparison.
		daily, monthly = orUnlimited(daily), orUnlimited(monthly)
		better := !found
		switch {
		case !found:
		case daily != bestDaily:
			better = daily > bestDaily
		case monthly != bestMonthly:
			better = monthly > bestMonthly
		default:
			better = group < best.Group
		}
		if better {
			best = Effective{Budget: l.Budget, Source: ScopeGroup, Group: group}
			bestDaily, bestMonthly, found = daily, monthly, true
		}
	}
	return best, found, nil
}

// orUnlimited is an amount to compare by: zero, no limit, is above every
// amount ParseUSD reads.
func orUnlimited(micros int64) int64 {
	if micros == 0 {
		return math.MaxInt64
	}
	return micros
}
