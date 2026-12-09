package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bboxsys/store"
)

// The records whose fields are sealed at rest, and the fields. A record's
// kind follows from its store key; the field's label is part of the
// associated data (sealContext), so a value moved to another field of the
// same record does not open either.

// sealKind is what a sealed value is counted as (SealedReport).
type sealKind int

const (
	sealSeeds sealKind = iota
	sealIdentityTokens
	sealAPITokens
	sealSecretVersions
	sealTOTP
	sealOIDC
	sealKinds
)

// sealKindNames are the kinds as SealedReport's JSON and the logs name them.
var sealKindNames = [sealKinds]string{"seeds", "identity_tokens", "api_tokens", "secret_versions", "totp_secrets", "oidc_secrets"}

// sealedField is one sealed field of a record: its JSON name, its label
// and its kind.
type sealedField struct {
	name  string
	label string
	kind  sealKind
}

var (
	seedFields     = []sealedField{{"seed", "seed", sealSeeds}}
	identityFields = []sealedField{{"seed", "seed", sealSeeds}, {"token", "token", sealIdentityTokens}}
	apiTokenFields = []sealedField{{"token", "token", sealAPITokens}}
	versionFields  = []sealedField{{"sealed", "sealed", sealSecretVersions}}
	// Both TOTP fields share a label, so an enrolment moves the pending
	// value into secret within the record.
	totpFields = []sealedField{{"secret", "totp", sealTOTP}, {"pending_secret", "totp", sealTOTP}}
	oidcFields = []sealedField{{"client_secret", "client_secret", sealOIDC}}
)

const (
	operatorKeyPrefix = "operator:"
	accountKeyPrefix  = "account:"
)

// sealedFieldsOf names the sealed fields of the record at key, or nil for
// a record with none.
func sealedFieldsOf(key string) []sealedField {
	if strings.HasPrefix(key, operatorKeyPrefix) || strings.HasPrefix(key, accountKeyPrefix) {
		return seedFields
	}
	// Scoped records are {accountID}:{prefix}:{key}.
	parts := strings.SplitN(key, ":", 3)
	if len(parts) != 3 || parts[0] == "" {
		return nil
	}
	switch parts[1] {
	case "user", "service", "agent":
		return identityFields
	case "apitoken":
		return apiTokenFields
	case secretVersionPrefix:
		return versionFields
	case totpPrefix:
		return totpFields
	case "oidcconn":
		return oidcFields
	}
	return nil
}

// errSealedRecord is a record of a sealed kind that is not a JSON object,
// whose sealed field is not a string, or that holds a sealed field under
// another spelling of its name (aliasedFields).
var errSealedRecord = errors.New("the record does not parse")

// aliasedFields answers the sealed fields that the record m, at a key whose
// sealed fields are fields, holds under a name that differs from the
// field's but equals it under case folding. encoding/json fills a struct
// field from such a key as from its own name, so its value would be read
// without being opened.
func aliasedFields(fields []sealedField, m map[string]json.RawMessage) []sealedField {
	var out []sealedField
	for name := range m {
		for _, f := range fields {
			if name != f.name && strings.EqualFold(name, f.name) {
				out = append(out, f)
			}
		}
	}
	return out
}

// sealedAliases is aliasedFields of the record raw at key; nil for a
// record of no sealed kind or one that does not parse.
func sealedAliases(key string, raw []byte) []sealedField {
	fields := sealedFieldsOf(key)
	if fields == nil {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return aliasedFields(fields, m)
}

// mapSealedFields calls fn with every non-empty sealed field of the record
// at key and writes back what fn answers. It answers raw itself when no
// field changed. fn's error is returned as it is.
func mapSealedFields(key string, raw []byte, fn func(f sealedField, value string) (string, error)) ([]byte, error) {
	fields := sealedFieldsOf(key)
	if fields == nil {
		return raw, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, errSealedRecord
	}
	if len(aliasedFields(fields, m)) > 0 {
		return nil, errSealedRecord
	}
	changed := false
	for _, f := range fields {
		rv, ok := m[f.name]
		if !ok || string(rv) == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal(rv, &value); err != nil {
			return nil, errSealedRecord
		}
		if value == "" {
			continue
		}
		out, err := fn(f, value)
		if err != nil {
			return nil, err
		}
		if out == value {
			continue
		}
		enc, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		m[f.name] = enc
		changed = true
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(m)
}

// sealRecord seals the sealed fields of raw, the record to be written at
// key.
func (s *Store) sealRecord(key string, raw []byte) ([]byte, error) {
	return mapSealedFields(key, raw, func(f sealedField, value string) (string, error) {
		return s.secrets.seal(value, sealContext{Key: key, Label: f.label})
	})
}

// openRecord opens the sealed fields of raw, the record read at key. A
// field that is in clear, enc1, or does not open is an error naming the
// label and the kind.
func (s *Store) openRecord(key string, raw []byte) ([]byte, error) {
	return mapSealedFields(key, raw, func(f sealedField, value string) (string, error) {
		return s.secrets.open(value, sealContext{Key: key, Label: f.label})
	})
}

// sealedJSON is the JSON of v with its sealed fields sealed for key: what
// a write of v at key stores, also inside a transaction.
func (s *Store) sealedJSON(key string, v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return s.sealRecord(key, raw)
}

// putSealed writes v at key with its sealed fields sealed. v is not
// changed.
func (s *Store) putSealed(key string, v any) error {
	raw, err := s.sealedJSON(key, v)
	if err != nil {
		return err
	}
	return s.Update(func(tx *store.Tx) error { return tx.Put(key, raw) })
}

// getSealed reads the record at key into v with its sealed fields opened.
// A missing key is badger.ErrKeyNotFound, as GetOne answers it.
func (s *Store) getSealed(key string, v any) error {
	var raw []byte
	err := s.View(func(tx *store.Tx) error {
		var err error
		raw, err = tx.Get(key)
		return err
	})
	if err != nil {
		return err
	}
	opened, err := s.openRecord(key, raw)
	if err != nil {
		s.logSealFailure(key, 1)
		return err
	}
	return json.Unmarshal(opened, v)
}

// scanSealed calls fn with every record under prefix (taken verbatim) and
// its sealed fields opened. A record that does not open is skipped and
// counted in one log line; fn's error ends the scan.
func (s *Store) scanSealed(prefix string, fn func(key string, opened []byte) error) error {
	failed, failedKey := 0, ""
	err := s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, value []byte) error {
			opened, err := s.openRecord(key, value)
			if err != nil {
				failed++
				failedKey = key
				return nil
			}
			return fn(key, opened)
		})
	})
	if failed > 0 {
		s.logSealFailure(failedKey, failed)
	}
	return err
}

// listSealed unmarshals every record under prefix into the slice out
// points to, with sealed fields opened; records that do not open are
// skipped (scanSealed).
func listSealed[T any](s *Store, prefix string, out *[]T) error {
	return s.scanSealed(prefix, func(_ string, opened []byte) error {
		var v T
		if err := json.Unmarshal(opened, &v); err != nil {
			return err
		}
		*out = append(*out, v)
		return nil
	})
}

// findSealed unmarshals into v the first record under prefix for which
// match answers true, with its sealed fields opened. match sees the record
// as stored: it must look at public fields only. v is left untouched when
// no record matches, as GetOneByFilter does; a match that does not open is
// an error.
func (s *Store) findSealed(prefix string, match func(raw []byte) bool, v any) error {
	var foundKey string
	var found []byte
	err := s.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: prefix}, func(key string, value []byte) error {
			if !match(value) {
				return nil
			}
			foundKey, found = key, append([]byte(nil), value...)
			return store.ErrStop
		})
	})
	if err != nil || found == nil {
		return err
	}
	opened, err := s.openRecord(foundKey, found)
	if err != nil {
		s.logSealFailure(foundKey, 1)
		return err
	}
	return json.Unmarshal(opened, v)
}

// fieldIs answers a match for findSealed: the record's top-level string
// field name equals value. A record that does not hold value as JSON writes
// it is passed over without being decoded.
func fieldIs(name, value string) func(raw []byte) bool {
	encoded, _ := json.Marshal(value)
	return func(raw []byte) bool {
		if !bytes.Contains(raw, encoded) {
			return false
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return false
		}
		var got string
		return json.Unmarshal(m[name], &got) == nil && got == value
	}
}

// keyAccount and keyKind name, for a log line, the account and the record
// kind of a store key: never the key's name part.
func keyAccount(key string) string {
	if strings.HasPrefix(key, operatorKeyPrefix) || strings.HasPrefix(key, accountKeyPrefix) {
		return ""
	}
	account, _, _ := strings.Cut(key, ":")
	return account
}

func keyKind(key string) string {
	switch {
	case strings.HasPrefix(key, operatorKeyPrefix):
		return "operator"
	case strings.HasPrefix(key, accountKeyPrefix):
		return "account"
	}
	parts := strings.SplitN(key, ":", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// logSealFailure writes the one line a read that found sealed values that
// do not open leaves: the account, the kind, the count and the outcome.
func (s *Store) logSealFailure(key string, count int) {
	if s.log == nil {
		return
	}
	s.log.ErrorE().Str("accountID", keyAccount(key)).Str("kind", keyKind(key)).Int("count", count).
		Str("outcome", "not opened").Msg("admin store: sealed values could not be read")
}

// stripFields answers a GetStreamProjected transform that leaves the named
// fields out of each record, under any spelling encoding/json would read
// as the name (the same name under case folding).
func stripFields(names ...string) func(value []byte) ([]byte, bool) {
	return func(value []byte) ([]byte, bool) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(value, &m); err != nil {
			return nil, false
		}
		for k := range m {
			for _, n := range names {
				if strings.EqualFold(k, n) {
					delete(m, k)
					break
				}
			}
		}
		out, err := json.Marshal(m)
		if err != nil {
			return nil, false
		}
		return out, true
	}
}

// sealCounts counts values per kind, for the start pass's line and error.
type sealCounts [sealKinds]int

func (c sealCounts) total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

func (c sealCounts) String() string {
	parts := make([]string, 0, sealKinds)
	for k, v := range c {
		parts = append(parts, fmt.Sprintf("%s %d", sealKindNames[k], v))
	}
	return strings.Join(parts, ", ")
}

// errInvalidScope is an account ID that is empty or holds the ':' that
// separates the segments of a scoped key.
var errInvalidScope = errors.New("admin store: the account ID must be non-empty and contain no ':'")

// scopedRecordKey is store.ScopedKey with the check PutScoped makes.
func scopedRecordKey(accountID, prefix, key string) (string, error) {
	if accountID == "" || strings.Contains(accountID, ":") || prefix == "" || strings.Contains(prefix, ":") {
		return "", errInvalidScope
	}
	return store.ScopedKey(accountID, prefix, key), nil
}

func scopedRecordPrefix(accountID, prefix string) (string, error) {
	if accountID == "" || strings.Contains(accountID, ":") || prefix == "" || strings.Contains(prefix, ":") {
		return "", errInvalidScope
	}
	return store.ScopedPrefix(accountID, prefix), nil
}

func (s *Store) putScopedSealed(accountID, prefix, key string, v any) error {
	k, err := scopedRecordKey(accountID, prefix, key)
	if err != nil {
		return err
	}
	return s.putSealed(k, v)
}

func (s *Store) getScopedSealed(accountID, prefix, key string, v any) error {
	k, err := scopedRecordKey(accountID, prefix, key)
	if err != nil {
		return err
	}
	return s.getSealed(k, v)
}

func (s *Store) findScopedSealed(accountID, prefix string, match func(raw []byte) bool, v any) error {
	p, err := scopedRecordPrefix(accountID, prefix)
	if err != nil {
		return err
	}
	return s.findSealed(p, match, v)
}

func listScopedSealed[T any](s *Store, accountID, prefix string, out *[]T) error {
	p, err := scopedRecordPrefix(accountID, prefix)
	if err != nil {
		return err
	}
	return listSealed(s, p, out)
}
