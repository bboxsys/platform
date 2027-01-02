package instance

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/memory"
	"github.com/bboxsys/platform/ai/rag"
	"github.com/philippgille/chromem-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowProvider answers a turn once it is let go, or once the run is
// cancelled, unless it is deaf.
type slowProvider struct {
	ai.Provider
	started chan struct{}
	release chan struct{}
	deaf    bool
}

func (p *slowProvider) Turn(ctx context.Context, in ai.TurnInput, emit func(ai.Event)) (*ai.Turn, error) {
	p.started <- struct{}{}
	done := ctx.Done()
	if p.deaf {
		done = nil
	}
	select {
	case <-p.release:
	case <-done:
		return nil, ctx.Err()
	}
	return p.Provider.Turn(context.WithoutCancel(ctx), in, emit)
}

func slowHarness(t *testing.T, deaf bool) (*harness, *slowProvider) {
	t.Helper()
	p := &slowProvider{started: make(chan struct{}, 1), release: make(chan struct{}), deaf: deaf}
	return newHarness(t, func(o *Options) {
		o.Providers = map[string]ai.ProviderFactory{ai.ProviderAnthropic: func(c ai.Credential) (ai.Provider, error) {
			inner, err := fakeFactory(c)
			p.Provider = inner
			return p, err
		}}
	}), p
}

// fill gives an account a conversation, a note, a fact and a document.
func fill(t *testing.T, inst *Instance, account string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, ai.NewStoreSessions(inst.Store()).Put(ctx, &ai.Session{AccountID: account, UserID: "alice", Title: "private"}))
	require.NoError(t, inst.Store().PutScoped(account, memory.NotesPrefix, "alice:/memories/a.md", map[string]string{"content": "private"}))
	embed := func(context.Context, string) ([]float32, error) { return []float32{1, 0}, nil }
	for _, purpose := range []string{DocumentsPurpose, "memory"} {
		col, err := inst.Index().Collection(account, purpose, embed)
		require.NoError(t, err)
		require.NoError(t, col.AddDocument(ctx, chromem.Document{ID: "1", Content: "private", Embedding: []float32{1, 0}}))
	}
}

// kept counts what an account has, collections by their documents.
func kept(t *testing.T, ix *rag.Index, inst *Instance, account string) (records, documents int) {
	t.Helper()
	for _, prefix := range accountRecords {
		keys := 0
		var rows []json.RawMessage
		require.NoError(t, inst.Store().Get(account+":"+prefix+":", &rows))
		keys += len(rows)
		records += keys
	}
	for _, purpose := range []string{DocumentsPurpose, "memory"} {
		col, err := ix.Collection(account, purpose, func(context.Context, string) ([]float32, error) { return []float32{1, 0}, nil })
		require.NoError(t, err)
		documents += col.Count()
	}
	return records, documents
}

// TestRemoveAccount: nothing of the account is left, on the disk either, and
// the others keep theirs, one whose id begins with the same letters too.
func TestRemoveAccount(t *testing.T) {
	h := newHarness(t, nil)
	for _, account := range []string{"ACCT", "ACCT2", "B"} {
		fill(t, h.inst, account)
	}
	ctx := context.Background()
	for _, bad := range []string{"", "ACCT:ai_session", ":"} {
		assert.Error(t, h.inst.RemoveAccount(ctx, bad))
	}
	require.NoError(t, h.inst.RemoveAccount(ctx, "ACCT"))
	require.NoError(t, h.inst.RemoveAccount(ctx, "ACCT"))
	require.NoError(t, h.inst.RemoveAccount(ctx, "nobody"))

	reopened, err := rag.Open(h.dir + "/" + IndexName)
	require.NoError(t, err)
	for account, want := range map[string]int{"ACCT": 0, "ACCT2": 2, "B": 2} {
		records, documents := kept(t, reopened, h.inst, account)
		assert.Equal(t, want, records, account)
		assert.Equal(t, want, documents, account)
	}
	// It stays gone: a session of it is refused, another's is not.
	rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"title":"t"}`)
	assert.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
	records, _ := kept(t, reopened, h.inst, "ACCT")
	assert.Zero(t, records)
}

// run starts a conversation whose answer does not come, and answers what
// tells that the request is over.
func (h *harness) run(t *testing.T, p *slowProvider) <-chan int {
	t.Helper()
	rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"title":"t"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	var session ai.Session
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
	over := make(chan int, 1)
	go func() {
		over <- h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+session.ID+"/messages", `{"content":"hi"}`).Code
	}()
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not start")
	}
	return over
}

// TestRemoveAccountEndsItsRun: a run that is going on is cancelled, and what
// it stores as it ends does not come back.
func TestRemoveAccountEndsItsRun(t *testing.T) {
	h, p := slowHarness(t, false)
	over := h.run(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, h.inst.RemoveAccount(ctx, "ACCT"))
	select {
	case <-over:
	case <-time.After(5 * time.Second):
		t.Fatal("the request goes on")
	}
	records, _ := kept(t, h.inst.Index(), h.inst, "ACCT")
	assert.Zero(t, records)
}

// TestRemoveAccountWaitsForARunThatDoesNotEnd: it says so and deletes nothing;
// asked again once the run has ended, it deletes everything.
func TestRemoveAccountWaitsForARunThatDoesNotEnd(t *testing.T) {
	h, p := slowHarness(t, true)
	over := h.run(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, h.inst.RemoveAccount(ctx, "ACCT"), context.DeadlineExceeded)
	records, _ := kept(t, h.inst.Index(), h.inst, "ACCT")
	assert.Equal(t, 1, records)

	close(p.release)
	<-over
	require.NoError(t, h.inst.RemoveAccount(context.Background(), "ACCT"))
	records, _ = kept(t, h.inst.Index(), h.inst, "ACCT")
	assert.Zero(t, records)
}
