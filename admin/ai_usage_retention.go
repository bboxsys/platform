package admin

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

// The retention may be another at each open. A record keeps the life it
// was written with, so records of one hour may expire a year apart, and
// the store has to know from which hour on no record an index counts has
// expired (exactFrom), and until when an hour's totals must stay on disk
// (hourEnd). Both follow from when the store kept its records for how
// long, which auv:retention holds: one usageEpoch per change, written at
// the open that makes it, before a record is stored under it.
//
// What the two rest on: a record of hour hr is stored at collectAhead
// before the hour at the earliest, at any time after that at the latest,
// and lives the retention of the epoch it is stored in. So
//
//   - an hour may hold an expired record at now once some epoch had begun,
//     and the hour could already have records, a retention ago;
//   - an hour's totals leave the disk only once that is so: what is
//     missing there is never read as "no records".
//
// Both only ever move forward, whatever the retention changes to.

// aiUsageRetentionKey holds the store's epochs, a JSON list of usageEpoch.
const aiUsageRetentionKey = "auv:retention"

// usageEpoch is a time over which the store wrote its records with one
// retention: from Since (Unix seconds; 0 is from the beginning) to the
// next epoch's.
type usageEpoch struct {
	Since     int64 `json:"since"`
	Retention int64 `json:"retention"` // seconds
}

func (e usageEpoch) retention() time.Duration { return time.Duration(e.Retention) * time.Second }

// retentionSlack is what a retention read from the expiry of a key may
// differ from the one it was written with: the expiry is in whole seconds,
// counted from a clock read a moment later.
const retentionSlack = time.Minute

// usageEpochs are a store's epochs, the oldest first.
type usageEpochs []usageEpoch

// end is when epoch i ends; the last has no end (false).
func (es usageEpochs) end(i int) (time.Time, bool) {
	if i+1 == len(es) {
		return time.Time{}, false
	}
	return time.Unix(es[i+1].Since, 0), true
}

// expired is the latest time whose records of epoch i have expired at now;
// false when none has.
func (es usageEpochs) expired(i int, now time.Time) (time.Time, bool) {
	last := now.Add(-es[i].retention())
	if es[i].Since != 0 && last.Before(time.Unix(es[i].Since, 0)) {
		return time.Time{}, false
	}
	if end, ok := es.end(i); ok && last.After(end) {
		last = end
	}
	return last, true
}

// exactFrom is the first hour of which no record has expired at now. With
// one epoch that is the hour after now less the retention; the hours
// before an epoch that has begun to expire all count as expired, their
// longer-lived records too. It never moves back: neither time nor a new
// epoch lowers it.
func (es usageEpochs) exactFrom(now time.Time) int64 {
	from := int64(math.MinInt64)
	for i := range es {
		if last, ok := es.expired(i, now); ok {
			from = max(from, hourOf(last.Add(collectAhead+time.Second))+1)
		}
	}
	return from
}

// hourEnd is when the totals of hour hr may leave the disk: two hours and
// a retention after the hour, or after the epoch began when that is
// later, the latest of the epochs that could store a record of the hour.
// By then exactFrom is past the hour.
func (es usageEpochs) hourEnd(hr int64) time.Time {
	var latest time.Time
	hour := time.Unix(hr*3600, 0)
	for i, e := range es {
		if end, ok := es.end(i); ok && end.Before(hour.Add(-collectAhead-time.Second)) {
			continue
		}
		start := hour
		if since := time.Unix(e.Since, 0); e.Since != 0 && since.After(start) {
			start = since
		}
		if at := start.Add(2*time.Hour + e.retention()); at.After(latest) {
			latest = at
		}
	}
	return latest
}

// next is es for a store opened at now with retention: a new epoch when
// it is not the last one's, without the epochs that no longer say
// anything: once a later one has begun to expire, exactFrom is past every
// hour before it.
func (es usageEpochs) next(now time.Time, retention time.Duration) usageEpochs {
	seconds := max(int64(retention/time.Second), 1)
	out := append(usageEpochs{}, es...)
	switch {
	case len(out) == 0:
		return usageEpochs{{Retention: seconds}}
	case out[len(out)-1].Retention != seconds:
		// A clock set back does not make an epoch begin before the last.
		out = append(out, usageEpoch{Since: max(now.Unix(), out[len(out)-1].Since, 1), Retention: seconds})
	}
	for i := len(out) - 1; i > 0; i-- {
		if _, ok := out.expired(i, now); ok {
			return out[i:]
		}
	}
	return out
}

// loadEpochs reads the store's epochs, adds one when the retention is not
// that of the last open, and writes them if they changed. A store a
// version before v0.67.0 wrote names none: its retention is read from the
// expiry of what it wrote (writtenRetention).
func (s *AIUsageStore) loadEpochs() error {
	now := s.now()
	var held usageEpochs
	err := s.Store.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(aiUsageRetentionKey))
		if errors.Is(err, badger.ErrKeyNotFound) {
			// A shorter one than it was is always safe: it only makes the
			// summary walk more hours.
			if r, ok := writtenRetention(txn); ok && r < s.retention-retentionSlack {
				held = usageEpochs{{Retention: max(int64((r-retentionSlack)/time.Second), 1)}}
			}
			return nil
		}
		if err != nil {
			return err
		}
		return item.Value(func(v []byte) error { return json.Unmarshal(v, &held) })
	})
	if err != nil {
		return err
	}
	s.epochs = held.next(now, s.retention)
	value, err := json.Marshal(s.epochs)
	if err != nil {
		return err
	}
	before, err := json.Marshal(held)
	if err != nil || string(before) == string(value) {
		return err
	}
	return s.Store.Update(func(tx *store.Tx) error { return tx.Put(aiUsageRetentionKey, value) })
}

// writtenRetention is the retention a store without epochs was written
// with, from the expiry of the newest hour's totals ({hour}+2h+retention)
// or, in one written before v0.41.0, of its newest records (stored at
// their id's time or later); false when it holds neither.
func writtenRetention(txn *badger.Txn) (time.Duration, bool) {
	const newest = 100
	found := false
	shortest := time.Duration(math.MaxInt64)
	scan := func(prefix string, start func(rest string) (time.Time, bool)) {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(prefix)
		opts.Reverse = true
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		n := 0
		// "~" sorts after every character of a key.
		for it.Seek([]byte(prefix + "~")); it.Valid() && n < newest; it.Next() {
			n++
			at, ok := start(string(it.Item().Key()[len(prefix):]))
			if expires := it.Item().ExpiresAt(); ok && expires != 0 {
				found = true
				shortest = min(shortest, time.Unix(int64(expires), 0).Sub(at))
			}
		}
	}
	scan(aiUsageHourPrefix, func(rest string) (time.Time, bool) {
		if len(rest) < 16 {
			return time.Time{}, false
		}
		hr, err := strconv.ParseUint(rest[:16], 16, 64)
		return time.Unix((int64(hr)+2)*3600, 0), err == nil
	})
	if !found {
		scan(aiUsageRecordPrefix, func(rest string) (time.Time, bool) {
			id, err := ulid.ParseStrict(rest)
			return ulid.Time(id.Time()), err == nil
		})
	}
	return shortest, found
}
