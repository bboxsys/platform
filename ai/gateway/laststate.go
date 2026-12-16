package gateway

import (
	"errors"
	"strings"
	"time"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// What the gateway last saw of each upstream is kept in its store under
// gateway_upstream:{name}, so the upstreams view answers the same after a
// restart. A record is written when the outcome kind changes (ok to
// failed, failed to ok, one error kind to another) or when the one
// written is more than lastStateInterval old, and what is pending is
// written when the server closes; never once per call.
const (
	lastStatePrefix   = "gateway_upstream:"
	lastStateInterval = time.Minute
)

// lastState is an upstream's stored record: the kind and time of its last
// failed call and the time of its last call that succeeded.
type lastState struct {
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
}

// noteResult records a call's outcome: kind is empty for a call that
// succeeded. It writes the record when it is due; a write that fails is
// logged and never fails the call.
func (u *upstream) noteResult(kind string) {
	now := time.Now().UTC()
	u.mu.Lock()
	if kind == "" {
		u.lastOKAt = now
	} else {
		u.lastError = kind
		u.lastErrAt = now
	}
	u.dirty = true
	due := u.persist != nil && (kind != u.savedKind || now.Sub(u.savedAt) >= lastStateInterval)
	if due {
		u.savedKind = kind
		u.savedAt = now
	}
	u.mu.Unlock()
	if due {
		u.flushState()
	}
}

// flushState writes the upstream's record when outcomes were noted since
// the last write. Writes of one upstream run one at a time, each with
// what was noted up to its start.
func (u *upstream) flushState() {
	if u.persist == nil {
		return
	}
	u.saveMu.Lock()
	defer u.saveMu.Unlock()
	u.mu.Lock()
	if !u.dirty {
		u.mu.Unlock()
		return
	}
	u.dirty = false
	rec := lastState{LastError: u.lastError}
	if !u.lastOKAt.IsZero() {
		t := u.lastOKAt
		rec.LastOKAt = &t
	}
	if !u.lastErrAt.IsZero() {
		t := u.lastErrAt
		rec.LastErrorAt = &t
	}
	u.mu.Unlock()
	if err := u.persist(rec); err != nil {
		u.mu.Lock()
		u.dirty = true
		u.mu.Unlock()
	}
}

// restore sets what the upstream last saw from its stored record.
func (u *upstream) restore(rec lastState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if rec.LastOKAt != nil {
		u.lastOKAt = rec.LastOKAt.UTC()
	}
	if rec.LastErrorAt != nil && rec.LastError != "" {
		u.lastError = rec.LastError
		u.lastErrAt = rec.LastErrorAt.UTC()
	}
	u.savedKind, u.savedAt = "", u.lastOKAt
	if u.lastErrAt.After(u.lastOKAt) {
		u.savedKind, u.savedAt = u.lastError, u.lastErrAt
	}
}

// writeLastState is the store write of one upstream's record.
func (s *Server) writeLastState(name string, rec lastState) error {
	return s.st.PutOne(lastStatePrefix+name, rec)
}

// attachLastState loads each configured upstream's record, deletes the
// records of upstreams no longer configured, and lets the upstreams write
// theirs. A record that cannot be read is logged and left out.
func (s *Server) attachLastState() {
	ups := s.catalog().upstreams
	for _, name := range sortedKeys(ups) {
		s.attachUpstreamState(name, ups[name])
	}
	var gone []string
	err := s.st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: lastStatePrefix, KeysOnly: true}, func(key string, _ []byte) error {
			if _, ok := ups[strings.TrimPrefix(key, lastStatePrefix)]; !ok {
				gone = append(gone, key)
			}
			return nil
		})
	})
	if err == nil && len(gone) > 0 {
		err = s.st.Update(func(tx *store.Tx) error {
			for _, key := range gone {
				if err := tx.Delete(key); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err != nil {
		s.Logger.WarnE().Str("reason", "store_prune").Msg("gateway: the records of removed upstreams were not pruned")
	}
}

// attachUpstreamState loads one upstream's record and lets it write its
// own: at the start, and for an upstream a console write adds or changes.
func (s *Server) attachUpstreamState(name string, up *upstream) {
	var rec lastState
	err := s.st.GetOne(lastStatePrefix+name, &rec)
	switch {
	case err == nil:
		up.restore(rec)
	case !errors.Is(err, badger.ErrKeyNotFound):
		s.Logger.WarnE().Str("upstream", name).Str("reason", "store_read").Msg("gateway: the upstream's last call could not be read")
	}
	up.persist = func(rec lastState) error {
		s.stateMu.RLock()
		defer s.stateMu.RUnlock()
		if s.stateClosed {
			return nil
		}
		if err := s.putLastState(name, rec); err != nil {
			s.Logger.WarnE().Str("upstream", name).Str("reason", "store_write").Msg("gateway: the upstream's last call was not saved")
			return err
		}
		return nil
	}
}

// flushLastState writes what is pending of every upstream and stops
// further writes, before the store closes.
func (s *Server) flushLastState() {
	ups := s.catalog().upstreams
	for _, name := range sortedKeys(ups) {
		ups[name].flushState()
	}
	s.stateMu.Lock()
	s.stateClosed = true
	s.stateMu.Unlock()
}
