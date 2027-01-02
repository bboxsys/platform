package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/ai/memory"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteAccountTakesItsConversations: the deletion of an account, by its
// route, takes what the assistant keeps of it and nothing of another. While
// that fails the account stays on record and no host is told, and the
// deletion can be asked for again.
func TestDeleteAccountTakesItsConversations(t *testing.T) {
	as, tenant, _ := startTestAI(t, false)
	other := makeAccount(t, as, "other")
	super := makeTokenTestUser(t, as, as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})
	st := as.ai.Store()
	for _, account := range []string{tenant, other} {
		require.NoError(t, ai.NewStoreSessions(st).Put(context.Background(), &ai.Session{AccountID: account, UserID: "alice", Title: "private"}))
		require.NoError(t, st.PutScoped(account, memory.NotesPrefix, "alice:/memories/a.md", map[string]string{"content": "private"}))
	}
	left := func(account string) int {
		sessions, err := ai.NewStoreSessions(st).List(context.Background(), account, "alice")
		require.NoError(t, err)
		notes, err := memory.NewNotes(st).List(context.Background(), account, "alice")
		require.NoError(t, err)
		return len(sessions) + len(notes)
	}
	require.Equal(t, 2, left(tenant))
	var told []string
	as.OnAccountDeleted(func(id string) { told = append(told, id) })

	// A second assistant on the first one's store, whose index is closed: what
	// is kept there cannot all be deleted.
	whole := as.ai
	broken, err := instance.New(instance.Options{Name: "broken", Dir: t.TempDir(), Credentials: ai.StaticCredentials{}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = broken.Close() })
	require.NoError(t, broken.Index().Close())
	setAI := func(i *instance.Instance) {
		as.aiMu.Lock()
		defer as.aiMu.Unlock()
		as.ai = i
	}
	remove := func() int {
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, tokenRequest(t, as.AdminAccountID(), super, http.MethodDelete, "/api/v1/accounts/"+tenant, "", nil))
		return rr.Code
	}
	setAI(broken)
	assert.Equal(t, http.StatusInternalServerError, remove())
	setAI(whole)
	exists, err := as.Store().AccountExists(tenant)
	require.NoError(t, err)
	assert.True(t, exists)
	assert.Empty(t, told)
	assert.Equal(t, 2, left(tenant))

	require.Equal(t, http.StatusNoContent, remove())
	assert.Equal(t, []string{tenant}, told)
	assert.Zero(t, left(tenant))
	assert.Equal(t, 2, left(other))
	assert.Equal(t, http.StatusNotFound, remove())
}
