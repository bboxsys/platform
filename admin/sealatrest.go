package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
)

// sealVersionKey is the unscoped record that says the store is sealed at
// rest: every value of sealedFieldsOf is enc2, bound to its record.
const sealVersionKey = "seal_version"

// sealVersion is the version this platform writes and reads.
const sealVersion = 2

// sealPassBatch is how many records one transaction of the start pass
// writes at most.
const sealPassBatch = 1000

// sealVersionRecord is the marker's value.
type sealVersionRecord struct {
	Version int `json:"version"`
}

var (
	// errSealNewer is a store sealed by a newer platform.
	errSealNewer = errors.New("admin store: sealed by a newer platform")
	// errSealWrongKey is a sealed store the key does not open.
	errSealWrongKey = errors.New("secrets key: the key does not open this store")
	// errSealNoKey is a store that holds sealed values with no key file.
	errSealNoKey = errors.New("secrets key: the file is not there and the store holds sealed values")
)

// sealState is what NewStore needs to know before it reads or makes a key:
// the marker's version (0 without one), and, without a marker, whether any
// value of a sealed field is sealed already.
type sealState struct {
	version int
	sealed  bool
}

func readSealVersion(st *store.Store) (int, error) {
	var rec sealVersionRecord
	err := st.View(func(tx *store.Tx) error { return tx.GetJSON(sealVersionKey, &rec) })
	if errors.Is(err, badger.ErrKeyNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("admin store: the seal version does not read: %w", err)
	}
	if rec.Version < 1 {
		return 0, errors.New("admin store: the seal version does not read")
	}
	return rec.Version, nil
}

func (s *Store) readSealState() (sealState, error) {
	version, err := readSealVersion(s.Store)
	if err != nil || version > 0 {
		return sealState{version: version}, err
	}
	var state sealState
	err = s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			if sealedFieldsOf(key) == nil {
				return nil
			}
			_, _ = mapSealedFields(key, value, func(_ sealedField, v string) (string, error) {
				if sealFormat(v) != "" {
					state.sealed = true
				}
				return v, nil
			})
			if state.sealed {
				return store.ErrStop
			}
			return nil
		})
	})
	return state, err
}

// checkSealedStore is the start of a store that has the marker: a newer
// version is refused, and every operator's seed must open with the key.
func (s *Store) checkSealedStore(version int) error {
	if version > sealVersion {
		return errSealNewer
	}
	failed := 0
	err := s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: operatorKeyPrefix}, func(key string, value []byte) error {
			if _, err := s.openRecord(key, value); err != nil {
				failed++
			}
			return nil
		})
	})
	if err != nil {
		return fmt.Errorf("admin store: %w", err)
	}
	if failed > 0 {
		return errSealWrongKey
	}
	return nil
}

// sealAtRest is the one-time pass of a store without the marker: every
// value of a sealed field, in clear or enc1, is sealed again as enc2 under
// its record, at most sealPassBatch records a transaction, and then the
// marker is written. A value that does not open with the key fails it
// before anything is written, with the counts per kind. An enc2 value that
// opens (a pass cut short) stays as it is.
func (s *Store) sealAtRest() error {
	started := time.Now()
	var failed, resealed sealCounts
	unreadable := 0
	var keys []string
	err := s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			if sealedFieldsOf(key) == nil {
				return nil
			}
			rewrite := false
			_, err := mapSealedFields(key, value, func(f sealedField, v string) (string, error) {
				if _, ok := s.resealValue(key, f, v); !ok {
					failed[f.kind]++
					return v, nil
				}
				if sealFormat(v) != sealedPrefix {
					resealed[f.kind]++
					rewrite = true
				}
				return v, nil
			})
			if err != nil {
				unreadable++
				return nil
			}
			if rewrite {
				keys = append(keys, key)
			}
			return nil
		})
	})
	if err != nil {
		return fmt.Errorf("admin store: the seal pass could not read the store: %w", err)
	}
	if failed.total() > 0 {
		return fmt.Errorf("secrets key: %d values do not open with the key (%s)", failed.total(), failed)
	}
	for start := 0; start < len(keys); start += sealPassBatch {
		batch := keys[start:min(start+sealPassBatch, len(keys))]
		err := s.Update(func(tx *store.Tx) error {
			for _, key := range batch {
				value, err := tx.Get(key)
				if err != nil {
					return err
				}
				out, err := mapSealedFields(key, value, func(f sealedField, v string) (string, error) {
					sealed, ok := s.resealValue(key, f, v)
					if !ok {
						return "", fmt.Errorf("sealed %s: %w", f.label, errSealOpen)
					}
					return sealed, nil
				})
				if err != nil {
					return err
				}
				if err := tx.Put(key, out); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("admin store: the seal pass could not write: %w", err)
		}
	}
	marker, err := json.Marshal(sealVersionRecord{Version: sealVersion})
	if err != nil {
		return err
	}
	if err := s.Update(func(tx *store.Tx) error { return tx.Put(sealVersionKey, marker) }); err != nil {
		return fmt.Errorf("admin store: the seal version could not be written: %w", err)
	}
	if s.log != nil {
		ev := s.log.InfoE()
		for k, n := range resealed {
			ev = ev.Int(sealKindNames[k], n)
		}
		ev.Int("records", len(keys)).Int("unreadable", unreadable).
			Int64("durationMs", time.Since(started).Milliseconds()).Msg("admin store: sealed at rest")
	}
	return nil
}

// resealValue is the enc2 value v of field f of the record at key becomes:
// an enc2 value that opens stays, an enc1 value or one in clear is sealed.
// ok is false for a value that does not open.
func (s *Store) resealValue(key string, f sealedField, v string) (string, bool) {
	at := sealContext{Key: key, Label: f.label}
	if sealFormat(v) == sealedPrefix {
		_, err := s.secrets.open(v, at)
		return v, err == nil
	}
	plain, err := s.secrets.openLegacy(v)
	if err != nil {
		return "", false
	}
	sealed, err := s.secrets.seal(plain, at)
	if err != nil {
		return "", false
	}
	return sealed, true
}
