package usage

import (
	"context"
	"sync"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queuedLocal is a QueuedLocal that records which method it was handed
// each record through.
type queuedLocal struct {
	fakeLocal
	qmu    sync.Mutex
	queued []Record
}

func (q *queuedLocal) QueueRecord(r Record) {
	q.qmu.Lock()
	q.queued = append(q.queued, r)
	q.qmu.Unlock()
}

// A Local that can queue is handed each record through QueueRecord, never
// PutRecord, so that RecordRun does not wait for its write (0069).
func TestRecordRunQueuesToAQueuedLocal(t *testing.T) {
	local := &queuedLocal{}
	r, err := NewRecorder(RecorderOptions{Instance: "gateway", Store: newStore(t), Local: local})
	require.NoError(t, err)
	defer r.Close()

	r.RecordRun(context.Background(), ai.RunRecord{AccountID: "ACCT", Model: "m", Turns: 1})
	r.RecordRun(context.Background(), ai.RunRecord{AccountID: "ACCT", Model: "m", Turns: 1})

	n, _ := local.counts()
	assert.Zero(t, n, "PutRecord is not called")
	local.qmu.Lock()
	defer local.qmu.Unlock()
	require.Len(t, local.queued, 2)
	assert.Less(t, local.queued[0].ID, local.queued[1].ID, "queued in the order they were made")
	assert.Equal(t, int64(2), r.Totals().Runs)
}
