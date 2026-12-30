package admin

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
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
//     has its aux key, and again in each transaction that stores records
//     while that holds: a later record without an aux key was stored by
//     an older version (indexCurrent);
//   - auv:retention is the retentions the store was opened with
//     (ai_usage_retention.go).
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
	// as hold them: a record stored meanwhile waits for one batch (tens of
	// milliseconds).
	aiUsageCountBatch = 1024
)

// usageDigest is the hex of the first 16 bytes of a SHA-256 of parts, each
// preceded by its length.
func usageDigest(parts ...string) string {
	var room [512]byte // enough for most combinations: no allocation
	b := room[:0]
	for _, p := range parts {
		b = binary.AppendUvarint(b, uint64(len(p)))
		b = append(b, p...)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// instanceRange is the prefix of the aux keys of an instance's records.
func instanceRange(instance string) string {
	return aiUsageByInstancePrefix + usageDigest(instance) + ":"
}

// usageComboFields is how many fields a combination has, and
// usageComboFields1 how many it had before it had the last two, whom a
// gateway call was made for. A value written then decodes with those
// empty, which is what its records have, and the older version reads one
// written now without them: neither needs the records counted again.
const (
	usageComboFields  = 10
	usageComboFields1 = 8
)

func (c usageCombo) fields() [usageComboFields]string {
	return [usageComboFields]string{c.instance, c.model, c.account, c.identity, c.alias, c.operation, c.provider, c.sender,
		c.onBehalfAccount, c.onBehalfUser}
}

func comboFromFields(f [usageComboFields]string) usageCombo {
	return usageCombo{f[0], f[1], f[2], f[3], f[4], f[5], f[6], f[7], f[8], f[9]}
}

func (c runCombo) fields() [4]string { return [4]string{c.instance, c.host, c.account, c.model} }

// hourKey is the key of one hour's totals of c. A combination that names
// nobody the call was made for keeps the key it had before those fields
// were part of it, so its hour goes on in the value already stored.
func hourKey(hr int64, c usageCombo) string {
	all := c.fields()
	f := all[:]
	if c.onBehalfAccount == "" && c.onBehalfUser == "" {
		f = f[:usageComboFields1]
	}
	return fmt.Sprintf("%s%016x:%s", aiUsageHourPrefix, uint64(hr), usageDigest(f...))
}

func countKey(minute int64, c runCombo) string {
	return fmt.Sprintf("%s%016x:%s", aiUsageCountPrefix, uint64(minute/60), usageDigest(c.instance, c.host, c.account, c.model))
}

// persistedHour is the stored form of one hour's totals of one combination.
type persistedHour struct {
	Hour   int64                    `json:"h"`
	Combo  [usageComboFields]string `json:"c"`
	Totals usage.Totals             `json:"t"`
	First  time.Time                `json:"f"`
	Last   time.Time                `json:"l"`
}

// persistedCount is the stored form of the counts of one combination whose
// records expire in one hour: [minute, records] pairs, the minute as the
// ledger of runCounts has it. Sender is the sender whose share the
// combination takes, "" for the overflow and where it takes none.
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
	r         *usage.Record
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

// txIndex gathers the persisted index writes of one transaction: each
// aggregate is read from the transaction once, changed in memory by every
// record of the transaction, and written once by flush. The caller holds
// s.mu.
type txIndex struct {
	s      *AIUsageStore
	tx     *store.Tx
	now    time.Time
	hours  map[hourSlot]*pendingHour
	counts map[countSlot]*pendingCount
	aux    []usagePut
	// entries and bytes are what flush will write, as Tx.Fits counts them,
	// with room for the aggregates to grow; cost and senderCost are what
	// the new combinations add to the indexes in memory, as their bounds
	// count them.
	entries    int
	bytes      int64
	cost       int64
	senderCost map[string]int64
	// mark is set while the index is current: flush writes the version
	// key again, so that its version stays that of the newest record
	// (indexCurrent).
	mark bool
	// runs are the run combinations this transaction charged: the counts
	// in memory hold a combination once, whatever its expiry hours.
	runs map[runCombo]bool
}

type hourSlot struct {
	hr int64
	c  usageCombo
}

type pendingHour struct {
	key string
	p   persistedHour
	ttl time.Duration
}

type countSlot struct {
	hr int64 // of the expiry minute
	c  runCombo
}

type pendingCount struct {
	key string
	p   persistedCount
	ttl time.Duration
}

func (s *AIUsageStore) newTxIndex(tx *store.Tx) *txIndex {
	now := s.now()
	s.dropExpired(now)
	x := &txIndex{s: s, tx: tx, now: now, hours: map[hourSlot]*pendingHour{}, counts: map[countSlot]*pendingCount{},
		senderCost: map[string]int64{}, runs: map[runCombo]bool{}, mark: s.byInstance.Load()}
	if x.mark {
		x.entries, x.bytes = 1, s.Store.EntrySize(aiUsageVersionKey, len(aiUsageIndexVersion))
	}
	return x
}

// The room an aggregate's value is given before it is written: the
// totals, the times and the minutes besides its strings.
const (
	pendingHourRoom  = 512
	pendingCountRoom = 60*24 + 128
)

// add counts r, whose records expire in minute, with its aux key written
// with recordTTL. extraEntries and extraBytes are what the caller writes
// beside it. Unless force, it changes nothing and answers fits false when
// the transaction could not hold them all. A combination neither the
// transaction nor the indexes in memory hold is counted under the
// overflow (usageCombo.overBound) when the indexes' bounds refuse it,
// with the combinations this transaction adds counted against them.
func (x *txIndex) add(r *usage.Record, minute int64, recordTTL time.Duration, extraEntries int, extraBytes int64, force bool) (ix indexedRecord, fits bool, err error) {
	s := x.s
	held := s.index.counts.size() + s.index.hours.size() + x.cost
	full := held >= s.indexLimit
	// The host's own records and its gateway's take no sender's share: the
	// latter have a sender and no source account (collect).
	sender, share := r.Sender, s.indexLimit/usageSenderShares
	if r.Sender == "" || r.SourceAccount == "" {
		sender, share = "", 0
	}
	ix = indexedRecord{r: r, minute: minute}
	entries, size, cost := extraEntries, extraBytes, int64(0)
	costs := map[string]int64{}

	// The summary's hour, while the index still holds it.
	var hs hourSlot
	var newHour *pendingHour
	if hr := hourOf(r.At); hr >= s.index.hours.prunedBefore {
		ttl := s.epochs.hourEnd(hr).Sub(x.now)
		if ttl >= time.Second {
			hs = hourSlot{hr, comboOf(*r)}
			for x.hours[hs] == nil {
				if newHour, err = x.loadHour(hs, ttl); err != nil {
					return ix, false, err
				}
				if newHour != nil || hs.c == hourOverflow {
					break
				}
				hcost, payer := usageAggCost+hs.c.bytes(), hs.c.payer()
				most := s.indexLimit / usageSenderShares
				if hs.c.claims() {
					most = claimShare(s.indexLimit, held)
				}
				over := payer != "" && s.index.hours.senderBytes[payer]+x.senderCost["h"+payer]+hcost > most
				if !full && !over {
					costs["h"+payer] += hcost
					cost += hcost
					break
				}
				hs.c = hs.c.overBound()
			}
			if x.hours[hs] == nil {
				if newHour == nil {
					newHour = &pendingHour{key: hourKey(hs.hr, hs.c), p: persistedHour{Hour: hs.hr, Combo: hs.c.fields(), First: r.At, Last: r.At}, ttl: ttl}
				}
				entries++
				size += s.Store.EntrySize(newHour.key, int(hs.c.bytes())+pendingHourRoom)
			}
			ix.inHours, ix.hour, ix.hourCombo = true, hs.hr, hs.c
		}
	}

	// The run count.
	cs := countSlot{minute / 60, runCombo{r.Instance, r.Host, r.AccountID, r.Model}}
	var newCount *pendingCount
	newRun := false
	countTTL := time.Duration(0)
	if minute != neverExpires {
		// Kept a second past the hour's end; the ledger drops each minute
		// on time.
		countTTL = time.Unix((minute/60+1)*3600+1, 0).Sub(x.now)
	}
	keepCount := minute == neverExpires || countTTL >= time.Second
	if x.counts[cs] == nil {
		if newCount, err = x.loadCount(cs, countTTL); err != nil {
			return ix, false, err
		}
		if newCount == nil {
			if _, held := s.index.counts.ids[cs.c]; !held && !x.runs[cs.c] {
				ccost := runComboCost + cs.c.bytes()
				if full || (share > 0 && s.index.counts.senderBytes[sender]+x.senderCost["c"+sender]+ccost > share) {
					cs.c, sender = runOverflow, ""
					if x.counts[cs] == nil {
						if newCount, err = x.loadCount(cs, countTTL); err != nil {
							return ix, false, err
						}
					}
				} else {
					costs["c"+sender] += ccost
					cost += ccost
					newRun = true
				}
			}
		}
	}
	if x.counts[cs] == nil && keepCount {
		if newCount == nil {
			newCount = &pendingCount{key: countKey(minute, cs.c), p: persistedCount{Combo: cs.c.fields(), Sender: sender}, ttl: countTTL}
		}
		entries++
		size += s.Store.EntrySize(newCount.key, int(cs.c.bytes())+len(sender)+pendingCountRoom)
	}
	ix.runCombo, ix.sender = cs.c, sender

	// The record under its instance.
	aux := usagePut{instanceRange(r.Instance) + r.ID, nil, recordTTL}
	entries++
	size += s.Store.EntrySize(aux.key, 0)

	if !force && !x.tx.Fits(x.entries+entries, x.bytes+size) {
		return ix, false, nil
	}
	x.entries += entries
	x.bytes += size
	x.cost += cost
	for k, v := range costs {
		x.senderCost[k] += v
	}
	if newRun {
		x.runs[cs.c] = true
	}
	if ix.inHours {
		h := x.hours[hs]
		if h == nil {
			h = newHour
			x.hours[hs] = h
		}
		h.p.Totals.Add(*r)
		if r.At.Before(h.p.First) {
			h.p.First = r.At
		}
		if r.At.After(h.p.Last) {
			h.p.Last = r.At
		}
	}
	if keepCount {
		c := x.counts[cs]
		if c == nil {
			c = newCount
			x.counts[cs] = c
		}
		c.p.add(minute)
	}
	x.aux = append(x.aux, aux)
	return ix, true, nil
}

// loadHour reads the stored aggregate of a slot; nil when there is none.
func (x *txIndex) loadHour(hs hourSlot, ttl time.Duration) (*pendingHour, error) {
	h := &pendingHour{key: hourKey(hs.hr, hs.c), ttl: ttl}
	found, err := getJSON(x.tx, h.key, &h.p)
	if err != nil || !found {
		return nil, err
	}
	return h, nil
}

// loadCount reads the stored counts of a slot; nil when there are none.
func (x *txIndex) loadCount(cs countSlot, ttl time.Duration) (*pendingCount, error) {
	c := &pendingCount{key: fmt.Sprintf("%s%016x:%s", aiUsageCountPrefix, uint64(cs.hr), usageDigest(cs.c.instance, cs.c.host, cs.c.account, cs.c.model)), ttl: ttl}
	found, err := getJSON(x.tx, c.key, &c.p)
	if err != nil || !found {
		return nil, err
	}
	return c, nil
}

// flush writes what the transaction gathered.
func (x *txIndex) flush() error {
	for _, h := range x.hours {
		v, err := json.Marshal(h.p)
		if err != nil {
			return err
		}
		if err := (usagePut{h.key, v, h.ttl}).put(x.tx); err != nil {
			return err
		}
	}
	for _, c := range x.counts {
		v, err := json.Marshal(c.p)
		if err != nil {
			return err
		}
		if err := (usagePut{c.key, v, c.ttl}).put(x.tx); err != nil {
			return err
		}
	}
	for _, p := range x.aux {
		if err := p.put(x.tx); err != nil {
			return err
		}
	}
	if x.mark && len(x.aux) > 0 {
		return x.tx.Put(aiUsageVersionKey, []byte(aiUsageIndexVersion))
	}
	return nil
}

// indexStored adds a record whose transaction has committed to the
// indexes in memory, where txIndex.add counted it; the caller holds s.mu.
func (s *AIUsageStore) indexStored(ix indexedRecord) {
	if !s.index.filling && !s.index.ready {
		return
	}
	s.dropExpired(s.now())
	if ix.inHours {
		s.index.hours.addTo(ix.hour, ix.hourCombo, *ix.r)
	}
	s.index.counts.add(ix.runCombo, ix.sender, ix.minute, 1, false, 0)
	s.noteOverflow()
}

// indexBatch is a batch of values of one persisted index on its way
// through loadIndexes, and the room they are decoded in. A load has a few
// and uses them again and again.
type indexBatch struct {
	hour bool   // of auh:, else of auc:
	vals []byte // the values, one after the other
	ends []int  // where each ends in vals
	// hours or counts are the decoded values, ok those that decoded.
	hours  []persistedHour
	counts []persistedCount
	ok     []bool
}

const (
	// indexBatchValues is how many values an indexBatch holds,
	// indexLoadWorkers the most goroutines that decode them.
	indexBatchValues = 128
	indexLoadWorkers = 8
)

func (b *indexBatch) reset(hour bool) {
	b.hour, b.vals, b.ends = hour, b.vals[:0], b.ends[:0]
}

func (b *indexBatch) decode() {
	if b.ok == nil {
		b.ok = make([]bool, indexBatchValues)
	}
	if b.hour && b.hours == nil {
		b.hours = make([]persistedHour, indexBatchValues)
	}
	if !b.hour && b.counts == nil {
		b.counts = make([]persistedCount, indexBatchValues)
	}
	start := 0
	for i, end := range b.ends {
		v := b.vals[start:end]
		start = end
		if b.hour {
			b.hours[i] = persistedHour{}
			b.ok[i] = json.Unmarshal(v, &b.hours[i]) == nil
		} else {
			b.counts[i] = persistedCount{Minutes: b.counts[i].Minutes[:0]}
			b.ok[i] = json.Unmarshal(v, &b.counts[i]) == nil
		}
	}
}

// addTo adds the decoded values to the indexes.
func (b *indexBatch) addTo(counts *runCounts, hours *usageHours) {
	for i := range b.ends {
		if !b.ok[i] {
			continue
		}
		if b.hour {
			p := &b.hours[i]
			hours.addAgg(p.Hour, comboFromFields(p.Combo), &usageAgg{totals: p.Totals, first: p.First, last: p.Last})
			continue
		}
		p := &b.counts[i]
		c := runCombo{p.Combo[0], p.Combo[1], p.Combo[2], p.Combo[3]}
		for _, m := range p.Minutes {
			if m[1] > 0 {
				counts.add(c, p.Sender, m[0], int(m[1]), false, 0)
			}
		}
	}
}

// loadIndexes reads the persisted indexes of txn into counts and hours,
// but for the hours that hours has pruned. They are unbounded here: they
// were bounded as they were written. The values are
// decoded by a few workers, a batch at a time, and added by one goroutine;
// the batches go round, so that beside the indexes themselves the load
// holds the same few buffers however many keys there are. It answers how
// many keys it read.
func loadIndexes(ctx context.Context, txn *badger.Txn, counts *runCounts, hours *usageHours) (int, error) {
	workers := min(runtime.GOMAXPROCS(0), indexLoadWorkers)
	free := make(chan *indexBatch, workers+2)
	for range cap(free) {
		free <- &indexBatch{}
	}
	read := make(chan *indexBatch)
	decoded := make(chan *indexBatch)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for b := range read {
				b.decode()
				decoded <- b
			}
		})
	}
	go func() {
		wg.Wait()
		close(decoded)
	}()
	added := make(chan struct{})
	go func() {
		defer close(added)
		for b := range decoded {
			b.addTo(counts, hours)
			free <- b
		}
	}()

	n := 0
	readPrefix := func(prefix, from string) error {
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(prefix)
		// Each value is read once, in place: no copies made ahead.
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		b := <-free
		b.reset(prefix == aiUsageHourPrefix)
		// An iteration that ends early gives its batch away too.
		defer func() { read <- b }()
		for it.Seek([]byte(from)); it.Valid(); it.Next() {
			if n%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			n++
			if err := it.Item().Value(func(v []byte) error {
				b.vals = append(b.vals, v...)
				b.ends = append(b.ends, len(b.vals))
				return nil
			}); err != nil {
				return err
			}
			if len(b.ends) == indexBatchValues {
				read <- b
				b = <-free
				b.reset(prefix == aiUsageHourPrefix)
			}
		}
		return ctx.Err()
	}
	// The keys of the hours sort by the hour (hourKey).
	from := aiUsageHourPrefix
	if hours.prunedBefore > 0 {
		from += fmt.Sprintf("%016x", uint64(hours.prunedBefore))
	}
	err := readPrefix(aiUsageHourPrefix, from)
	if err == nil {
		err = readPrefix(aiUsageCountPrefix, aiUsageCountPrefix)
	}
	close(read)
	<-added
	return n, err
}

// indexCurrent reports whether every record is counted in the persisted
// indexes, and the version of the store from which the fill counts the
// records otherwise (0: every record). The version key is written at the
// end of a count and in every transaction that stores records while the
// index is current, so every record of a version up to the key's has its
// aux key. A later record without one was stored by a version before
// v0.41.0 (a downgrade and back), wherever its id sorts.
func (s *AIUsageStore) indexCurrent() (current bool, since uint64, err error) {
	checked := 0
	err = s.Store.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(aiUsageVersionKey))
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		ours := false
		if err := item.Value(func(v []byte) error {
			ours = string(v) == aiUsageIndexVersion
			return nil
		}); err != nil || !ours {
			return err
		}
		since = item.Version()
		opts := badger.DefaultIteratorOptions
		opts.Prefix = []byte(aiUsageRecordPrefix)
		opts.PrefetchValues = false
		opts.SinceTs = since
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			id := string(it.Item().Key()[len(aiUsageRecordPrefix):])
			var r struct {
				Instance string `json:"instance"`
			}
			if it.Item().Value(func(v []byte) error { return json.Unmarshal(v, &r) }) != nil || r.Instance == "" {
				// The count passes over it as well.
				continue
			}
			checked++
			_, err := txn.Get([]byte(instanceRange(r.Instance) + id))
			if errors.Is(err, badger.ErrKeyNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		current = true
		return nil
	})
	if err == nil && current && checked > 0 {
		// The records after the key all have theirs: the next open need
		// not look at them again.
		err = s.Store.Update(func(tx *store.Tx) error {
			return tx.Put(aiUsageVersionKey, []byte(aiUsageIndexVersion))
		})
	}
	return current, since, err
}

// storedRecord is a record the count of an older store read, with its
// expiry (Unix seconds, 0 for none).
type storedRecord struct {
	r         usage.Record
	expiresAt uint64
}

// countStoredRecords counts the records of txn of a version after since
// (every record when 0) that have no aux key in the persisted indexes and
// in the indexes in memory, in batches under s.mu, and then writes the
// version key. It answers how many records it read and how many it
// counted.
func (s *AIUsageStore) countStoredRecords(ctx context.Context, txn *badger.Txn, since uint64) (read, counted int, err error) {
	opts := badger.DefaultIteratorOptions
	opts.Prefix = []byte(aiUsageRecordPrefix)
	opts.PrefetchValues = false
	opts.SinceTs = since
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
		// Decoded in the batch's own room, which every batch uses again.
		batch = append(batch, storedRecord{expiresAt: item.ExpiresAt()})
		r := &batch[len(batch)-1].r
		if item.Value(func(v []byte) error { return json.Unmarshal(v, r) }) != nil || r.ID == "" || r.Instance == "" {
			batch = batch[:len(batch)-1]
			continue
		}
		read++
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
	done := make([]indexedRecord, 0, len(batch))
	for start := 0; start < len(batch); {
		done = done[:0]
		end := start
		err := s.Store.Update(func(tx *store.Tx) error {
			done, end = done[:0], start
			x := s.newTxIndex(tx)
			for end < len(batch) {
				sr := &batch[end]
				has, err := tx.Has(instanceRange(sr.r.Instance) + sr.r.ID)
				if err != nil {
					return err
				}
				recordTTL := time.Duration(0)
				if sr.expiresAt != 0 {
					recordTTL = time.Unix(int64(min(sr.expiresAt, uint64(neverExpires))), 0).Sub(x.now)
				}
				if has || (sr.expiresAt != 0 && recordTTL < time.Second) {
					end++
					continue
				}
				ix, fits, err := x.add(&sr.r, expiryMinute(sr.expiresAt), recordTTL, 0, 0, len(done) == 0)
				if err != nil {
					return err
				}
				if !fits {
					break
				}
				done = append(done, ix)
				end++
			}
			return x.flush()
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
