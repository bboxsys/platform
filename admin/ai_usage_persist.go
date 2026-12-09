package admin

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// The indexes of ai_usage_index.go are kept on disk as well, written in the
// transaction of each record, so that an open reads them instead of every
// record:
//
//   - auh:{hour}:{digest} is one hour's totals of one combination of the
//     summary's fields (persistedHour), kept until the summary no longer
//     reads that hour from the index;
//   - auc:{hour}:{digest} is the run counts of one combination of the runs'
//     filters whose records expire in that hour, by minute
//     (persistedCount), kept until the hour has ended;
//   - aux:{digest}:{ULID} is one key per record under its instance, with
//     the record's expiry: RunsPage filtered by an instance reads that
//     range, and the key says the record is counted in the two above;
//   - auv:index is the version of the three, written once every record
//     has its aux key.
//
// A digest is the first 16 bytes of a SHA-256 of the values, so no value a
// publisher chooses is part of a key. The combinations are those the
// indexes in memory hold, bounds included: a record over them is written
// under the overflow combination, as it is counted in memory. A store
// written before v0.41.0 has no version key: the fill at its first open
// counts every record without an aux key, once, and then writes the key.

const (
	aiUsageHourPrefix       = "auh:"
	aiUsageCountPrefix      = "auc:"
	aiUsageByInstancePrefix = "aux:"
	aiUsageVersionKey       = "auv:index"
	aiUsageIndexVersion     = "1"

	// aiUsageCountBatch is how many records the count of an older store
	// reads before it writes them, under the lock, in as few transactions
	// as hold them.
	aiUsageCountBatch = 512
)

// usageDigest is the hex of the first 16 bytes of a SHA-256 of parts, each
// preceded by its length.
func usageDigest(parts ...string) string {
	h := sha256.New()
	var n [binary.MaxVarintLen64]byte
	for _, p := range parts {
		_, _ = h.Write(n[:binary.PutUvarint(n[:], uint64(len(p)))])
		_, _ = io.WriteString(h, p)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// instanceRange is the prefix of the aux keys of an instance's records.
func instanceRange(instance string) string {
	return aiUsageByInstancePrefix + usageDigest(instance) + ":"
}

func (c usageCombo) fields() [8]string {
	return [8]string{c.instance, c.model, c.account, c.identity, c.alias, c.operation, c.provider, c.sender}
}

func comboFromFields(f [8]string) usageCombo {
	return usageCombo{f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7]}
}

func (c runCombo) fields() [4]string { return [4]string{c.instance, c.host, c.account, c.model} }

func hourKey(hr int64, c usageCombo) string {
	f := c.fields()
	return fmt.Sprintf("%s%016x:%s", aiUsageHourPrefix, uint64(hr), usageDigest(f[:]...))
}

func countKey(minute int64, c runCombo) string {
	return fmt.Sprintf("%s%016x:%s", aiUsageCountPrefix, uint64(minute/60), usageDigest(c.instance, c.host, c.account, c.model))
}

// persistedHour is the stored form of one hour's totals of one combination.
type persistedHour struct {
	Hour   int64        `json:"h"`
	Combo  [8]string    `json:"c"`
	Totals usage.Totals `json:"t"`
	First  time.Time    `json:"f"`
	Last   time.Time    `json:"l"`
}

// persistedCount is the stored form of the counts of one combination whose
// records expire in one hour: [minute, records] pairs, the minute as the
// ledger of runCounts has it. Sender is the sender that made the
// combination, "" for the overflow.
type persistedCount struct {
	Combo   [4]string  `json:"c"`
	Sender  string     `json:"s,omitempty"`
	Minutes [][2]int64 `json:"m"`
}

func (p *persistedCount) add(minute int64) {
	for i := range p.Minutes {
		if p.Minutes[i][0] == minute {
			p.Minutes[i][1]++
			return
		}
	}
	p.Minutes = append(p.Minutes, [2]int64{minute, 1})
}

// usagePut is one write of a record's transaction; a zero ttl is none.
type usagePut struct {
	key   string
	value []byte
	ttl   time.Duration
}

func (p usagePut) put(tx *store.Tx) error {
	if p.ttl > 0 {
		return tx.PutWithTTL(p.key, p.value, p.ttl)
	}
	return tx.Put(p.key, p.value)
}

// indexedRecord is where a stored record is counted: what its transaction
// wrote to the persisted indexes, and what indexStored adds to the indexes
// in memory once it has committed.
type indexedRecord struct {
	r         usage.Record
	inHours   bool
	hour      int64
	hourCombo usageCombo
	minute    int64
	runCombo  runCombo
	sender    string
}

// getJSON reads key into v; found is false when there is none.
func getJSON(tx *store.Tx, key string, v any) (found bool, err error) {
	err = tx.GetJSON(key, v)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return false, nil
	}
	return err == nil, err
}

// indexWrites answers the writes that count r, whose records expire in
// minute, in the persisted indexes, and its aux key with recordTTL; the
// caller holds s.mu. A combination neither tx nor the indexes in memory
// hold is counted under the overflow when the indexes' bounds refuse it,
// as addBounded decides.
func (s *AIUsageStore) indexWrites(tx *store.Tx, r usage.Record, minute int64, recordTTL time.Duration) (indexedRecord, []usagePut, error) {
	now := s.now()
	s.dropExpired(now)
	full := s.index.counts.size()+s.index.hours.size() >= s.indexLimit
	share := int64(0)
	if r.Sender != "" {
		share = s.indexLimit / usageSenderShares
	}
	ix := indexedRecord{r: r, minute: minute}
	puts := make([]usagePut, 0, 3)

	// The summary's hour, while the index still holds it.
	if hr := hourOf(r.At); hr >= s.index.hours.prunedBefore {
		ttl := time.Unix((hr+2)*3600, 0).Add(s.retention).Sub(now)
		if ttl >= time.Second {
			c := comboOf(r)
			var agg persistedHour
			found, err := getJSON(tx, hourKey(hr, c), &agg)
			if err == nil && !found && s.index.hours.overflows(c, full, share) {
				c = hourOverflow
				found, err = getJSON(tx, hourKey(hr, c), &agg)
			}
			if err != nil {
				return ix, nil, err
			}
			if !found {
				agg = persistedHour{Hour: hr, Combo: c.fields(), First: r.At, Last: r.At}
			}
			agg.Totals.Add(r)
			if r.At.Before(agg.First) {
				agg.First = r.At
			}
			if r.At.After(agg.Last) {
				agg.Last = r.At
			}
			v, err := json.Marshal(agg)
			if err != nil {
				return ix, nil, err
			}
			puts = append(puts, usagePut{hourKey(hr, c), v, ttl})
			ix.inHours, ix.hour, ix.hourCombo = true, hr, c
		}
	}

	// The run count.
	rc, sender := runCombo{r.Instance, r.Host, r.AccountID, r.Model}, r.Sender
	var cnt persistedCount
	found, err := getJSON(tx, countKey(minute, rc), &cnt)
	if err == nil && !found && s.index.counts.overflows(rc, sender, full, share) {
		rc, sender = runOverflow, ""
		found, err = getJSON(tx, countKey(minute, rc), &cnt)
	}
	if err != nil {
		return ix, nil, err
	}
	if !found {
		cnt = persistedCount{Combo: rc.fields(), Sender: sender}
	}
	cnt.add(minute)
	ix.runCombo, ix.sender = rc, sender
	countTTL := time.Duration(0)
	if minute != neverExpires {
		// Kept a second past the hour's end; the ledger drops each minute
		// on time.
		countTTL = time.Unix((minute/60+1)*3600+1, 0).Sub(now)
	}
	if minute == neverExpires || countTTL >= time.Second {
		v, err := json.Marshal(cnt)
		if err != nil {
			return ix, nil, err
		}
		puts = append(puts, usagePut{countKey(minute, rc), v, countTTL})
	}

	// The record under its instance.
	puts = append(puts, usagePut{instanceRange(r.Instance) + r.ID, nil, recordTTL})
	return ix, puts, nil
}

// indexStored adds a record whose transaction has committed to the
// indexes in memory, where indexWrites counted it; the caller holds s.mu.
func (s *AIUsageStore) indexStored(ix indexedRecord) {
	if !s.index.filling && !s.index.ready {
		return
	}
	s.dropExpired(s.now())
	if ix.inHours {
		s.index.hours.addTo(ix.hour, ix.hourCombo, ix.r)
	}
	s.index.counts.add(ix.runCombo, ix.sender, ix.minute, 1, false, 0)
	s.noteOverflow()
}

// loadIndexes reads the persisted indexes of txn into counts and hours,
// unbounded: they were bounded as they were written. It answers how many
// keys it read.
func loadIndexes(ctx context.Context, txn *badger.Txn, counts *runCounts, hours *usageHours) (int, error) {
	n := 0
	read := func(prefix string, fn func(v []byte) error) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(prefix)
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			if n%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			n++
			if err := it.Item().Value(fn); err != nil {
				return err
			}
		}
		return nil
	}
	err := read(aiUsageHourPrefix, func(v []byte) error {
		var p persistedHour
		if json.Unmarshal(v, &p) != nil {
			return nil
		}
		hours.addAgg(p.Hour, comboFromFields(p.Combo), &usageAgg{totals: p.Totals, first: p.First, last: p.Last})
		return nil
	})
	if err != nil {
		return n, err
	}
	err = read(aiUsageCountPrefix, func(v []byte) error {
		var p persistedCount
		if json.Unmarshal(v, &p) != nil {
			return nil
		}
		c := runCombo{p.Combo[0], p.Combo[1], p.Combo[2], p.Combo[3]}
		for _, m := range p.Minutes {
			if m[1] > 0 {
				counts.add(c, p.Sender, m[0], int(m[1]), false, 0)
			}
		}
		return nil
	})
	return n, err
}

// indexCurrent reports whether every record is counted in the persisted
// indexes: the version key is this version's, and the newest record has
// its aux key, which a version before v0.41.0 that wrote records since
// does not write.
func (s *AIUsageStore) indexCurrent() (bool, error) {
	current := false
	err := s.Store.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(aiUsageVersionKey))
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := item.Value(func(v []byte) error {
			current = string(v) == aiUsageIndexVersion
			return nil
		}); err != nil || !current {
			return err
		}
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(aiUsageRecordPrefix)
		opts.Reverse = true
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		it.Seek([]byte(aiUsageRecordPrefix + "~"))
		if !it.Valid() {
			return nil
		}
		id := string(it.Item().Key()[len(aiUsageRecordPrefix):])
		var r struct {
			Instance string `json:"instance"`
		}
		if it.Item().Value(func(v []byte) error { return json.Unmarshal(v, &r) }) != nil {
			return nil
		}
		_, err = txn.Get([]byte(instanceRange(r.Instance) + id))
		if errors.Is(err, badger.ErrKeyNotFound) {
			current = false
			return nil
		}
		return err
	})
	return current, err
}

// storedRecord is a record the count of an older store read, with its
// expiry (Unix seconds, 0 for none).
type storedRecord struct {
	r         usage.Record
	expiresAt uint64
}

// countStoredRecords counts the records of txn that have no aux key in the
// persisted indexes and in the indexes in memory, in batches under s.mu,
// and then writes the version key. It answers how many records it read
// and how many it counted.
func (s *AIUsageStore) countStoredRecords(ctx context.Context, txn *badger.Txn) (read, counted int, err error) {
	opts := badger.DefaultIteratorOptions
	opts.Prefix = []byte(aiUsageRecordPrefix)
	opts.PrefetchValues = false
	it := txn.NewIterator(opts)
	defer it.Close()
	batch := make([]storedRecord, 0, aiUsageCountBatch)
	flush := func() error {
		n, err := s.countBatch(batch)
		counted += n
		batch = batch[:0]
		return err
	}
	for it.Rewind(); it.Valid(); it.Next() {
		if err := ctx.Err(); err != nil {
			return read, counted, err
		}
		item := it.Item()
		var r usage.Record
		if item.Value(func(v []byte) error { return json.Unmarshal(v, &r) }) != nil || r.ID == "" || r.Instance == "" {
			continue
		}
		read++
		batch = append(batch, storedRecord{r: r, expiresAt: item.ExpiresAt()})
		if len(batch) == aiUsageCountBatch {
			if err := flush(); err != nil {
				return read, counted, err
			}
		}
	}
	if err := flush(); err != nil {
		return read, counted, err
	}
	if err := ctx.Err(); err != nil {
		return read, counted, err
	}
	return read, counted, s.Store.Update(func(tx *store.Tx) error {
		return tx.Put(aiUsageVersionKey, []byte(aiUsageIndexVersion))
	})
}

// countBatch counts the records of batch that have no aux key yet, under
// s.mu, in as few transactions as hold them.
func (s *AIUsageStore) countBatch(batch []storedRecord) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	counted := 0
	for start := 0; start < len(batch); {
		var done []indexedRecord
		end := start
		err := s.Store.Update(func(tx *store.Tx) error {
			done, end = done[:0], start
			for end < len(batch) {
				sr := batch[end]
				aux := instanceRange(sr.r.Instance) + sr.r.ID
				has, err := tx.Has(aux)
				if err != nil {
					return err
				}
				recordTTL := time.Duration(0)
				if sr.expiresAt != 0 {
					recordTTL = time.Unix(int64(min(sr.expiresAt, uint64(neverExpires))), 0).Sub(s.now())
				}
				if has || (sr.expiresAt != 0 && recordTTL < time.Second) {
					end++
					continue
				}
				ix, puts, err := s.indexWrites(tx, sr.r, expiryMinute(sr.expiresAt), recordTTL)
				if err != nil {
					return err
				}
				var size int64
				for _, p := range puts {
					size += s.Store.EntrySize(p.key, len(p.value))
				}
				if len(done) > 0 && !tx.Fits(len(puts), size) {
					return nil
				}
				for _, p := range puts {
					if err := p.put(tx); err != nil {
						return err
					}
				}
				done = append(done, ix)
				end++
			}
			return nil
		})
		if err != nil {
			return counted, err
		}
		for _, ix := range done {
			s.indexStored(ix)
		}
		counted += len(done)
		start = end
	}
	return counted, nil
}
