package budget

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// The keys, all under "ai_budget:" so that the store may be one the host
// shares with other data. Ids and group names are escaped
// (store.EscapeKeySegment), so one with a ':' stays one segment.
//
//	ai_budget:limit:default_account              the Limit, JSON
//	ai_budget:limit:default_user
//	ai_budget:limit:account:{accountID}
//	ai_budget:limit:user:{accountID}:{userID}
//	ai_budget:limit:group:{accountID}:{group}
//	ai_budget:spend:d:{YYYY-MM-DD}:{accountID}:{userID}   micros, a decimal integer
//	ai_budget:spend:m:{YYYY-MM}:{accountID}:{userID}
//
// An account's own counter has an empty userID, so it sorts before its
// users'. The period comes before the ids: the spend of a period is one
// range, and so is everything older than a period, which is what lets a
// listing and a prune read nothing else.
const (
	limitPrefix = "ai_budget:limit:"
	dayPrefix   = "ai_budget:spend:d:"
	monthPrefix = "ai_budget:spend:m:"

	dayLayout   = "2006-01-02"
	monthLayout = "2006-01"
)

func limitKey(scope, accountID, userID string) string {
	switch scope {
	case ScopeAccount:
		return limitPrefix + store.JoinKey(scope, accountID)
	case ScopeUser:
		return limitPrefix + store.JoinKey(scope, accountID, userID)
	}
	return limitPrefix + scope
}

// groupLimitKey is the key of the allowance of a group's members.
func groupLimitKey(accountID, group string) string {
	return limitPrefix + store.JoinKey(ScopeGroup, accountID, group)
}

func dayKey(t time.Time, accountID, userID string) string {
	return dayPrefix + t.Format(dayLayout) + ":" + store.JoinKey(accountID, userID)
}

func monthKey(t time.Time, accountID, userID string) string {
	return monthPrefix + t.Format(monthLayout) + ":" + store.JoinKey(accountID, userID)
}

// dayEnd and monthEnd are when the UTC period of t, a time in UTC, ends.
func dayEnd(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
}

func monthEnd(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}

// readCounter reads one counter; one that does not exist is zero.
func readCounter(tx *store.Tx, key string) (int64, error) {
	raw, err := tx.Get(key)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return parseCounter(key, raw)
}

func parseCounter(key string, raw []byte) (int64, error) {
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("budget: the counter %s is not a number", key)
	}
	return n, nil
}
