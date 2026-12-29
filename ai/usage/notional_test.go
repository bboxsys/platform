package usage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/store"
)

func notionalRun(micros int64) ai.RunRecord {
	r := run(1, "")
	r.Usage.CostMicros, r.Usage.CostReported, r.Notional = micros, true, true
	return r
}

func spentRun(micros int64) ai.RunRecord {
	r := run(1, "")
	r.Usage.CostMicros = micros
	return r
}

// Totals keep the cost of a notional record apart in everything they do,
// and count its tokens as any other's.
func TestTotalsKeepNotionalCostApart(t *testing.T) {
	spent, notional := Record{RunRecord: spentRun(5)}, Record{RunRecord: notionalRun(70)}
	tokens := spent.Usage.InputTokens
	var a, b Totals
	a.Add(spent)
	a.Add(notional)
	b.Add(notional)
	want := func(what string, got Totals, runs, spentMicros, notionalMicros int64) {
		t.Helper()
		if got.Runs != runs || got.Usage.CostMicros != spentMicros || got.NotionalMicros != notionalMicros || got.Usage.InputTokens != runs*tokens {
			t.Errorf("%s = %+v, want %d runs, %d spent, %d notional", what, got, runs, spentMicros, notionalMicros)
		}
	}
	want("added", a, 2, 5, 70)
	if b.Usage.CostReported {
		t.Error("a notional cost counts as a reported one")
	}
	a.merge(b)
	want("merged", a, 3, 5, 140)
	a.unmerge(b)
	want("unmerged", a, 2, 5, 70)
	a.remove(notional)
	want("removed", a, 1, 5, 0)

	v, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(v, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["notional_micros"]; ok {
		t.Errorf("totals without a notional cost name one: %s", v)
	}
}

// The recorder's record says what its run said, and its totals, those of
// the hours it stores and those it counts from the records of an earlier
// store alike, keep the two apart.
func TestARecorderCountsNotionalCostApart(t *testing.T) {
	s := newStore(t)
	local := &fakeLocal{}
	open := func() *Recorder {
		r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: local, HeartbeatInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		r.Start()
		return r
	}
	check := func(what string, got Totals) {
		t.Helper()
		if got.Runs != 2 || got.Usage.CostMicros != 5 || got.NotionalMicros != 70 {
			t.Errorf("%s = %+v, want 2 runs, 5 spent, 70 notional", what, got)
		}
	}
	r := open()
	r.RecordRun(context.Background(), spentRun(5))
	r.RecordRun(context.Background(), notionalRun(70))
	check("the totals", r.Totals())
	recs, err := r.Records(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || !recs[0].Notional || recs[0].Usage.CostMicros != 70 || recs[1].Notional {
		t.Errorf("records = %+v", recs)
	}
	r.Close()
	check("the stored hours", storedHours(t, s))
	r = open()
	check("the totals after a restart", r.Totals())
	r.Close()

	// The records alone, as a version before v0.41.0 left them.
	if err := s.DB.DropPrefix([]byte(HourPrefix)); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(tx *store.Tx) error { return tx.Delete(TotalsVersionKey) }); err != nil {
		t.Fatal(err)
	}
	r = open()
	defer r.Close()
	check("the totals counted from the records", r.Totals())
}
