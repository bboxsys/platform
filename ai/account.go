package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrAccountGone is what a session of a dropped account is refused with.
var ErrAccountGone = errors.New("ai: the account was deleted")

// dropPoll is the time between two looks at whether the runs have ended.
const dropPoll = 20 * time.Millisecond

// DropAccount ends what the service does for an account that was deleted: its
// runs are cancelled, no other starts, and no session of it is stored from now
// on. It returns once every run has ended, so that what the account has can be
// deleted and stays deleted, or with ctx's error. It deletes nothing itself
// (instance.Instance.RemoveAccount does), and may be called again. An account
// id is never given twice, so a dropped account stays dropped.
func (s *Service) DropAccount(ctx context.Context, accountID string) error {
	if accountID == "" {
		return errors.New("ai: an account is required")
	}
	s.goneMu.Lock() // waits for the sessions that are being stored
	s.gone[accountID] = true
	s.goneMu.Unlock()
	tick := time.NewTicker(dropPoll)
	defer tick.Stop()
	for s.cancelRuns(accountID) > 0 {
		select {
		case <-tick.C:
		case <-ctx.Done():
			return fmt.Errorf("ai: waiting for the runs of a deleted account: %w", ctx.Err())
		}
	}
	return nil
}

// cancelRuns cancels the account's runs and answers how many of its sessions
// are still locked.
func (s *Service) cancelRuns(accountID string) int {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	for run, account := range s.active {
		if account == accountID {
			run.cancel()
		}
	}
	locked := 0
	for key := range s.runs {
		if strings.HasPrefix(key, accountID+"\x00") {
			locked++
		}
	}
	return locked
}

func (s *Service) accountGone(accountID string) bool {
	s.goneMu.RLock()
	defer s.goneMu.RUnlock()
	return s.gone[accountID]
}

// putSession stores a session, unless its account was dropped.
func (s *Service) putSession(ctx context.Context, session *Session) error {
	s.goneMu.RLock()
	defer s.goneMu.RUnlock()
	if s.gone[session.AccountID] {
		return ErrAccountGone
	}
	return s.opts.Sessions.Put(ctx, session)
}
