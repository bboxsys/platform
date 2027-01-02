package instance

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/memory"
	"github.com/bboxsys/store"
)

// accountRecords are the prefixes, after the account's, of what the store has
// of an account's users. The usage records are not among them: they are of no
// conversation, count what was spent, and go with their retention.
var accountRecords = []string{ai.SessionPrefix, memory.NotesPrefix}

// RemoveAccount deletes what the instance keeps of an account that was
// deleted: its users' conversations and notes, the facts it remembers of them,
// and the account's documents. Its runs are cancelled first, and it returns
// with ctx's error when one does not end; then nothing was deleted, and it can
// be called again. The admin server calls it for its own assistant; a service
// that hosts one of its own calls it from AdminServer.OnAccountDeleted, or on
// tenant.notify.deleted.
func (i *Instance) RemoveAccount(ctx context.Context, accountID string) error {
	// The id becomes a prefix of what is deleted.
	if accountID == "" || strings.Contains(accountID, ":") {
		return errors.New("ai/instance: invalid account id")
	}
	if err := i.service.DropAccount(ctx, accountID); err != nil {
		return err
	}
	for _, prefix := range accountRecords {
		if err := i.st.DeleteByPrefix(store.ScopedPrefix(accountID, prefix)); err != nil {
			return fmt.Errorf("ai/instance: delete the account's records: %w", err)
		}
	}
	collections, err := i.index.RemoveAccount(accountID)
	if err != nil {
		return err
	}
	i.log.InfoE().Str("accountID", accountID).Int("collections", collections).Msg("ai: the conversations, notes, facts and documents of a deleted account are removed")
	return nil
}
