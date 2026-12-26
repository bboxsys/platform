package admin

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/bboxsys/store"
)

const (
	// aiGroupsLife is how long the groups read for a user are used before
	// the user is read again: a change of groups holds within it.
	aiGroupsLife = 5 * time.Second
	// maxAIGroupsCached bounds the users whose groups are kept. A full
	// cache is emptied.
	maxAIGroupsCached = 4096
)

// aiUserGroups answers the groups of a user (budget.Options.Groups) from
// the admin store, through a short-lived cache: the budgets ask at every
// decision, once or more for each model call of a run. Safe for concurrent
// use.
type aiUserGroups struct {
	st  *Store
	now func() time.Time

	mu    sync.Mutex
	known map[aiGroupsKey]aiGroupsEntry
}

type aiGroupsKey struct{ accountID, userID string }

type aiGroupsEntry struct {
	groups  []string
	expires time.Time
}

func newAIUserGroups(st *Store) *aiUserGroups {
	return &aiUserGroups{st: st, now: time.Now, known: map[aiGroupsKey]aiGroupsEntry{}}
}

// of answers the groups of the user of accountID whose public key userID
// is. An agent, a service and an id nobody has are in none. A store that
// cannot be read is an error, which is not kept. The answer is shared: it
// must not be changed.
func (g *aiUserGroups) of(accountID, userID string) ([]string, error) {
	// The life starts before the read, so a change made during it is not
	// hidden for longer.
	at := g.now()
	key := aiGroupsKey{accountID, userID}
	g.mu.Lock()
	e, ok := g.known[key]
	g.mu.Unlock()
	if ok && at.Before(e.expires) {
		return e.groups, nil
	}
	u, err := g.st.GetUserByPublicKey(accountID, userID)
	switch {
	case notOnRecord(err) || errors.Is(err, errInvalidScope):
		u = nil
	case err != nil:
		return nil, err
	}
	var groups []string
	if u != nil && u.PublicKey == userID {
		groups = u.Groups
	}
	g.keep(accountID, userID, groups, at)
	return groups, nil
}

// keep stores the groups read at a time, unless a later reading is there.
func (g *aiUserGroups) keep(accountID, userID string, groups []string, read time.Time) {
	key, expires := aiGroupsKey{accountID, userID}, read.Add(aiGroupsLife)
	g.mu.Lock()
	defer g.mu.Unlock()
	if e, ok := g.known[key]; ok {
		if e.expires.After(expires) {
			return
		}
	} else if len(g.known) >= maxAIGroupsCached {
		clear(g.known)
	}
	g.known[key] = aiGroupsEntry{groups: groups, expires: expires}
}

// eachUserGroups calls fn with the public key and the groups, each once,
// of every user of the accounts, in one pass over their records. It reads
// the public fields alone: nothing sealed is opened.
func (s *Store) eachUserGroups(accountIDs []string, fn func(accountID, publicKey string, groups []string)) error {
	return s.View(func(tx *store.Tx) error {
		for _, accountID := range accountIDs {
			prefix, err := scopedRecordPrefix(accountID, "user")
			if err != nil {
				continue // no account has such an id
			}
			err = tx.Scan(store.ScanOptions{Prefix: prefix}, func(_ string, value []byte) error {
				var u struct {
					PublicKey string   `json:"publicKey"`
					Groups    []string `json:"groups"`
				}
				if err := json.Unmarshal(value, &u); err != nil {
					return err
				}
				var groups []string
				for _, name := range u.Groups {
					if !slices.Contains(groups, name) {
						groups = append(groups, name)
					}
				}
				fn(accountID, u.PublicKey, groups)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// accountRef is what an account is called by.
type accountRef struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// accountRefs lists every account's id and name, by id, opening nothing
// sealed.
func (s *Store) accountRefs() ([]accountRef, error) {
	var out []accountRef
	err := s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: accountKeyPrefix}, func(_ string, value []byte) error {
			var a accountRef
			if err := json.Unmarshal(value, &a); err != nil {
				return err
			}
			out = append(out, a)
			return nil
		})
	})
	return out, err
}
