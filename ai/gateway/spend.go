package gateway

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// spendCounters are the spend counters a charge has changed and the
// recorder's writer has not committed yet: a charge reads and adds under
// mu, in memory and with reads of the store, and leaves the write to the
// writer (usage.Recorder.Write), so a call's end never waits on the
// store's commit, nor on another call's. A read of a counter takes its
// pending value first, under mu, and the store's otherwise: a value leaves
// pending only once it is committed.
type spendCounters struct {
	mu sync.Mutex
	// gen numbers the charges; pending holds, per key, the newest value
	// (or a deletion, by a prune) and the charge that set it.
	gen     uint64
	pending map[string]pendingSpend
}

type pendingSpend struct {
	value   int64
	deleted bool
	gen     uint64
}

// counterLocked reads a counter: its pending value, else the store's.
// found is false for a counter that does not exist. The caller holds
// s.spend.mu.
func (s *Server) counterLocked(key string) (v int64, found bool, err error) {
	if p, ok := s.spend.pending[key]; ok {
		return p.value, !p.deleted, nil
	}
	err = s.st.View(func(tx *store.Tx) error {
		raw, err := tx.Get(key)
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		v, err = strconv.ParseInt(string(raw), 10, 64)
		return err
	})
	return v, found, err
}

// counter reads one counter.
func (s *Server) counter(key string) (int64, error) {
	s.spend.mu.Lock()
	defer s.spend.mu.Unlock()
	v, _, err := s.counterLocked(key)
	return v, err
}

// setLocked records a charge's new value of a counter, or with deleted
// its deletion. The caller holds s.spend.mu.
func (s *Server) setLocked(key string, value int64, deleted bool) {
	if s.spend.pending == nil {
		s.spend.pending = map[string]pendingSpend{}
	}
	s.spend.pending[key] = pendingSpend{value: value, deleted: deleted, gen: s.spend.gen}
}

// olderLocked are the counters under prefix whose key sorts before
// prefix+cutoff (the dates in the keys sort as strings), stored or
// pending. The caller holds s.spend.mu.
func (s *Server) olderLocked(prefix, cutoff string) ([]string, error) {
	end := prefix + cutoff
	seen := map[string]bool{}
	err := s.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix, End: end, KeysOnly: true}, func(key string, _ []byte) error {
			seen[key] = true
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for key, p := range s.spend.pending {
		if strings.HasPrefix(key, prefix) && key < end {
			seen[key] = !p.deleted
		}
	}
	var old []string
	for key, live := range seen {
		if live {
			old = append(old, key)
		}
	}
	return old, nil
}

// budgetCharge adds a call's cost to the caller's spend in the current
// day and month, and to the upstream's spend in the current month
// (balance.go). A cost of 0 or less changes nothing.
func (s *Server) budgetCharge(c Caller, upstream string, costMicros int64) {
	s.budgetChargeAt(c, upstream, costMicros, time.Now())
}

// budgetChargeAt adds the cost to the counters, the caller's when it has
// an identity and the upstream's when one is named, under s.spend.mu, and
// hands their write to the recorder's writer, which commits them in one
// transaction with the newest values at its commit. A counter's first
// charge of a day (the caller's) or a month (the upstream's) prunes the
// old ones.
func (s *Server) budgetChargeAt(c Caller, upstream string, costMicros int64, now time.Time) {
	if costMicros <= 0 || (c.Identity == "" && upstream == "") {
		return
	}
	now = now.UTC()
	s.spend.mu.Lock()
	keys, err := s.chargeLocked(c.Identity, upstream, costMicros, now)
	s.spend.mu.Unlock()
	if err != nil {
		s.Logger.ErrorE().Err(err).Str("identity", c.Identity).Str("upstream", upstream).Msg("gateway: recording spend")
		return
	}
	committed := map[string]uint64{}
	puts := func() []usage.Put {
		s.spend.mu.Lock()
		defer s.spend.mu.Unlock()
		out := make([]usage.Put, 0, len(keys))
		for _, key := range keys {
			p, ok := s.spend.pending[key]
			if !ok {
				continue // an earlier commit wrote its newest value
			}
			committed[key] = p.gen
			out = append(out, usage.Put{Key: key, Value: []byte(strconv.FormatInt(p.value, 10)), Delete: p.deleted})
		}
		return out
	}
	done := func(err error) {
		if err != nil {
			// The values stay pending: the counters' next charge writes them.
			s.Logger.ErrorE().Err(err).Str("identity", c.Identity).Str("upstream", upstream).Msg("gateway: recording spend")
			return
		}
		s.spend.mu.Lock()
		defer s.spend.mu.Unlock()
		for key, gen := range committed {
			if p, ok := s.spend.pending[key]; ok && p.gen == gen {
				delete(s.spend.pending, key)
			}
		}
	}
	s.rec.Write(puts, done)
}

// chargeLocked adds the cost to the counters in memory and answers the
// keys it changed. The caller holds s.spend.mu.
func (s *Server) chargeLocked(identity, upstream string, costMicros int64, now time.Time) ([]string, error) {
	s.spend.gen++
	var keys []string
	add := func(key string) (bool, error) {
		v, found, err := s.counterLocked(key)
		if err != nil {
			return false, err
		}
		s.setLocked(key, v+costMicros, false)
		keys = append(keys, key)
		return !found, nil
	}
	prune := func(prefix, cutoff string) error {
		old, err := s.olderLocked(prefix, cutoff)
		for _, key := range old {
			s.setLocked(key, 0, true)
			keys = append(keys, key)
		}
		return err
	}
	y, m, _ := now.Date()
	monthCutoff := time.Date(y, m-keepMonths, 1, 0, 0, 0, 0, time.UTC).Format(monthLayout)
	if upstream != "" {
		newMonth, err := add(upstreamMonthKey(upstream, now))
		if err != nil {
			return nil, err
		}
		if newMonth {
			if err := prune(upstreamSpendPrefix+upstream+":m:", monthCutoff); err != nil {
				return nil, err
			}
		}
	}
	if identity == "" {
		return keys, nil
	}
	newDay, err := add(dayKey(identity, now))
	if err != nil {
		return nil, err
	}
	if _, err := add(monthKey(identity, now)); err != nil {
		return nil, err
	}
	if newDay {
		if err := prune(spendPrefix+identity+":d:", now.AddDate(0, 0, -keepDays).Format(dayLayout)); err != nil {
			return nil, err
		}
		if err := prune(spendPrefix+identity+":m:", monthCutoff); err != nil {
			return nil, err
		}
	}
	return keys, nil
}
