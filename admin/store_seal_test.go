package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reopenStore closes prev, when there is one, and opens the admin store at
// location with the key file beside it.
func reopenStore(t *testing.T, location string, prev *Store) *Store {
	t.Helper()
	if prev != nil {
		require.NoError(t, prev.Close())
	}
	st, err := NewStore(&AdminStoreOptions{Location: location, Application: "unit_testing", Component: "admin_store"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// sealedValues maps "{key} {field}" to the value as stored, for every
// non-empty sealed field of the store.
func sealedValues(t *testing.T, st *store.Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			// A record that does not parse has no value to list.
			_, _ = mapSealedFields(key, value, func(f sealedField, v string) (string, error) {
				out[key+" "+f.name] = v
				return v, nil
			})
			return nil
		})
	}))
	return out
}

// openedValues is sealedValues opened, each under its own record.
func openedValues(t *testing.T, st *Store) map[string]string {
	t.Helper()
	out := map[string]string{}
	for k, v := range sealedValues(t, st.Store) {
		key, field, _ := strings.Cut(k, " ")
		label := ""
		for _, f := range sealedFieldsOf(key) {
			if f.name == field {
				label = f.label
			}
		}
		plain, err := st.secrets.open(v, sealContext{Key: key, Label: label})
		require.NoError(t, err, k)
		out[k] = plain
	}
	return out
}

// unsealToLegacy turns a sealed store into one as v0.39.0 left it: each
// sealed value enc1, or in clear when inClear says so for its kind, and no
// marker.
func unsealToLegacy(t *testing.T, st *Store, inClear func(sealKind) bool) {
	t.Helper()
	rewrites := map[string][]byte{}
	require.NoError(t, st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			out, err := mapSealedFields(key, value, func(f sealedField, v string) (string, error) {
				plain, err := st.secrets.open(v, sealContext{Key: key, Label: f.label})
				if err != nil {
					return "", err
				}
				// TOTP secrets are bytes and were never kept in clear.
				if inClear(f.kind) && f.kind != sealTOTP {
					return plain, nil
				}
				return sealLegacy(t, st.secrets, plain), nil
			})
			if err != nil {
				return err
			}
			if string(out) != string(value) {
				rewrites[key] = out
			}
			return nil
		})
	}))
	require.NoError(t, st.Update(func(tx *store.Tx) error {
		for k, v := range rewrites {
			if err := tx.Put(k, v); err != nil {
				return err
			}
		}
		return tx.Delete(sealVersionKey)
	}))
}

// sealedTOTP seals a TOTP secret as the enrolment does.
func sealedTOTP(t *testing.T, st *Store, account, userID, secret string) string {
	t.Helper()
	sealed, err := st.secrets.seal(secret, totpSealContext(account, userID))
	require.NoError(t, err)
	return sealed
}

// fillEveryKind writes a record of every row of the contract's table of
// sealed values, through the store's own writes.
func fillEveryKind(t *testing.T, st *Store) (account string) {
	t.Helper()
	_, acct := bootstrapAccount(t, st, "acme")
	u, err := st.NewUser(&user.UserConfig{AccountID: acct.ID, Email: "seal@example.com", Password: "made-up-password"})
	require.NoError(t, err)
	// A stored token, as only a record from before v0.39.0 holds one.
	u.Token = "made-up-stored-token"
	require.NoError(t, st.PutUser(acct.ID, u))
	_, err = st.NewService(&user.UserConfig{AccountID: acct.ID, Name: "svc"})
	require.NoError(t, err)
	_, err = st.NewAgent(&user.UserConfig{AccountID: acct.ID, HostID: "host-1", Hostname: "host-1.example.com"})
	require.NoError(t, err)
	require.NoError(t, st.PutAPIToken(acct.ID, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "made-up-api-key"}))
	require.NoError(t, st.putSealed(store.ScopedKey(acct.ID, secretVersionPrefix, versionKey("db", 1)),
		&secretVersionRecord{Name: "db", Version: 1, Sealed: `{"password":"made-up-vault-value"}`}))
	// TOTP secrets are random bytes, not text.
	require.NoError(t, st.putTOTP(acct.ID, &totpRecord{UserID: u.ID,
		Secret:        sealedTOTP(t, st, acct.ID, u.ID, "\xff\x00made-up-totp-1\x80"),
		PendingSecret: sealedTOTP(t, st, acct.ID, u.ID, "made-up-totp-2")}))
	require.NoError(t, st.PutOIDCConnection(acct.ID, user.NewOIDCConnection(acct.ID, "acme", "https://idp.example.com", "client", "made-up-client-secret", "https://admin.example.com/cb")))
	return acct.ID
}

// TestStartSealsEveryKind: a store as v0.39.0 left it, with enc1 and clear
// values of every kind, is sealed at rest by its first start: every value
// is enc2 and reads back unchanged, the marker is 2, and the next start
// re-seals nothing.
func TestStartSealsEveryKind(t *testing.T) {
	for name, inClear := range map[string]func(sealKind) bool{
		"enc1":     func(sealKind) bool { return false },
		"in clear": func(sealKind) bool { return true },
		// v0.39.0's mix: seeds and tokens in clear, the rest enc1.
		"mixed": func(k sealKind) bool { return k == sealSeeds || k == sealIdentityTokens || k == sealOIDC },
	} {
		t.Run(name, func(t *testing.T) {
			location := filepath.Join(t.TempDir(), "admin.db")
			st := reopenStore(t, location, nil)
			account := fillEveryKind(t, st)
			want := openedValues(t, st)
			kinds := map[sealKind]bool{}
			for k := range want {
				key, _, _ := strings.Cut(k, " ")
				for _, f := range sealedFieldsOf(key) {
					kinds[f.kind] = true
				}
			}
			require.Len(t, kinds, int(sealKinds), "the fixture has every kind")
			unsealToLegacy(t, st, inClear)
			for k, v := range sealedValues(t, st.Store) {
				assert.False(t, strings.HasPrefix(v, sealedPrefix), k)
			}

			st = reopenStore(t, location, st)
			stored := sealedValues(t, st.Store)
			require.Len(t, stored, len(want))
			for k, v := range stored {
				assert.True(t, strings.HasPrefix(v, sealedPrefix), k)
			}
			assert.Equal(t, want, openedValues(t, st))
			version, err := readSealVersion(st.Store)
			require.NoError(t, err)
			assert.Equal(t, sealVersion, version)

			// The store's reads see the same values.
			u, _, err := st.GetUserByEmail("seal@example.com")
			require.NoError(t, err)
			assert.Equal(t, "made-up-stored-token", u.Token)
			_, err = st.GetAccountKeyPair(account)
			require.NoError(t, err)
			tok, err := st.GetAccountAPIToken(account, "model")
			require.NoError(t, err)
			assert.Equal(t, "made-up-api-key", tok.Token)
			rec, err := st.getTOTP(account, u.ID)
			require.NoError(t, err)
			secret, err := st.openTOTPSecret(account, u.ID, rec.Secret)
			require.NoError(t, err)
			assert.Equal(t, []byte("\xff\x00made-up-totp-1\x80"), secret, "the bytes survive the pass")

			// A second start re-seals nothing.
			st = reopenStore(t, location, st)
			assert.Equal(t, stored, sealedValues(t, st.Store))
		})
	}
}

// TestNewStoreNeedsItsKey: a sealed store, or one holding enc1 values,
// does not start without its key file and makes none; a wrong key and a
// newer marker are refused.
func TestNewStoreNeedsItsKey(t *testing.T) {
	root := t.TempDir()
	location := filepath.Join(root, "admin.db")
	keyPath := filepath.Join(root, secretsKeyFileName)
	st := reopenStore(t, location, nil)
	fillEveryKind(t, st)
	require.NoError(t, st.Close())
	key, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	open := func() error {
		st, err := NewStore(&AdminStoreOptions{Location: location, Application: "unit_testing", Component: "admin_store"})
		if err == nil {
			_ = st.Close()
		}
		return err
	}

	// No key file: refused, and none is written.
	require.NoError(t, os.Remove(keyPath))
	assert.ErrorIs(t, open(), errSealNoKey)
	assert.NoFileExists(t, keyPath)

	// Another key: refused.
	_, err = createSecretsKey(keyPath)
	require.NoError(t, err)
	assert.ErrorIs(t, open(), errSealWrongKey)

	// Its key: the store starts.
	require.NoError(t, os.WriteFile(keyPath, key, 0o600))
	require.NoError(t, open())

	// A marker above 2: refused.
	plain, err := store.NewStore(&store.Options{Location: location, Application: "unit_testing", Component: "admin_store"})
	require.NoError(t, err)
	require.NoError(t, plain.PutOne(sealVersionKey, sealVersionRecord{Version: 3}))
	require.NoError(t, plain.Close())
	assert.ErrorIs(t, open(), errSealNewer)

	// A store from before v0.40.0 with an enc1 value and no key file: refused.
	legacyRoot := t.TempDir()
	legacyLocation := filepath.Join(legacyRoot, "admin.db")
	legacy := reopenStore(t, legacyLocation, nil)
	fillEveryKind(t, legacy)
	unsealToLegacy(t, legacy, func(k sealKind) bool { return k != sealAPITokens })
	require.NoError(t, legacy.Close())
	require.NoError(t, os.Remove(filepath.Join(legacyRoot, secretsKeyFileName)))
	_, err = NewStore(&AdminStoreOptions{Location: legacyLocation, Application: "unit_testing", Component: "admin_store"})
	assert.ErrorIs(t, err, errSealNoKey)
	assert.NoFileExists(t, filepath.Join(legacyRoot, secretsKeyFileName))

	// A store from before v0.40.0 whose enc1 value another key sealed:
	// refused with the counts, and nothing is written.
	_, err = createSecretsKey(filepath.Join(legacyRoot, secretsKeyFileName))
	require.NoError(t, err)
	_, err = NewStore(&AdminStoreOptions{Location: legacyLocation, Application: "unit_testing", Component: "admin_store"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_tokens 1")
	plain, err = store.NewStore(&store.Options{Location: legacyLocation, Application: "unit_testing", Component: "admin_store"})
	require.NoError(t, err)
	version, err := readSealVersion(plain)
	require.NoError(t, err)
	assert.Zero(t, version, "no marker is written")
	for k, v := range sealedValues(t, plain) {
		assert.False(t, strings.HasPrefix(v, sealedPrefix), k)
	}
	require.NoError(t, plain.Close())
}

// TestSealedStoreRefusesClearAndMoved: a value moved to another record, or a clear one, written
// with PutScoped as a writer of the store or of a backup would, answer an
// error and no value through the secret and credential reads.
func TestSealedStoreRefusesClearAndMoved(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	const otherValue = "made-up-value-of-the-other-account"
	put := func(u tokenTestUser, account, name, value string) {
		r := f.as_(u, account, "PUT", "/api/v1/secrets/"+name, map[string]any{"values": map[string]string{"password": value}}, t)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
	put(f.tenantAdmin, f.tenant, "db", vaultSecretValue)
	put(f.otherAdmin, f.other, "db", otherValue)
	reader, bearer := f.agentToken(t, f.other, "reader")
	require.Equal(t, http.StatusOK, f.as_(f.otherAdmin, f.other, "PUT", "/api/v1/secrets/db/grants/"+reader.PublicKey, map[string]any{}, t).status)
	read := func() vaultReply { return f.do(t, bearer, f.other, "GET", "/api/v1/secrets/db/value", nil) }
	require.Equal(t, http.StatusOK, read().status)

	require.NoError(t, st.PutAPIToken(f.tenant, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "made-up-key-of-the-tenant"}))
	require.NoError(t, st.PutAPIToken(f.other, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "made-up-key-of-the-other"}))

	raw := func(key string) map[string]any {
		var m map[string]any
		v, err := st.GetOneRaw(key)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal([]byte(v), &m))
		return m
	}
	tenantVersion := store.ScopedKey(f.tenant, secretVersionPrefix, versionKey("db", 1))
	otherVersion := store.ScopedKey(f.other, secretVersionPrefix, versionKey("db", 1))
	tenantToken := store.ScopedKey(f.tenant, "apitoken", APITokenAccountOwner+":model")
	otherToken := store.ScopedKey(f.other, "apitoken", APITokenAccountOwner+":model")
	keep := raw(otherVersion)
	keepToken := raw(otherToken)
	write := func(key string, m map[string]any) {
		require.NoError(t, st.PutOne(key, m))
	}
	with := func(m map[string]any, field string, v any) map[string]any {
		out := map[string]any{}
		for k, x := range m {
			out[k] = x
		}
		out[field] = v
		return out
	}

	refused := func(row string) {
		t.Helper()
		r := read()
		assert.Equal(t, http.StatusInternalServerError, r.status, row)
		assert.Equal(t, "the secret could not be read", errorBody(t, r), row)
		f.noLeak(t, []string{vaultSecretValue, otherValue}, r.body)
	}

	// Row 2: the tenant's sealed document in the other's version record.
	write(otherVersion, with(keep, "sealed", raw(tenantVersion)["sealed"]))
	refused("a document of another account")

	// Row 4: the tenant's sealed credential key in the other's version record.
	write(otherVersion, with(keep, "sealed", raw(tenantToken)["token"]))
	refused("a credential key in a version record")

	// Row 6: a value in clear in the version record.
	write(otherVersion, with(keep, "sealed", `{"password":"planted"}`))
	refused("a value in clear")
	write(otherVersion, keep)
	require.Equal(t, http.StatusOK, read().status)

	// Row 4 and 5: the tenant's credential key, and its version document,
	// in the other's credential record; and a key in clear.
	for row, v := range map[string]any{
		"a credential key of another account":  raw(tenantToken)["token"],
		"a version document in a credential":   raw(tenantVersion)["sealed"],
		"a credential key in clear":            "made-up-planted-key",
		"a credential sealed for another kind": keep["sealed"],
	} {
		write(otherToken, with(keepToken, "token", v))
		_, err := st.GetAccountAPIToken(f.other, "model")
		assert.Error(t, err, row)
		visible, err := st.GetAccountAPITokens(f.other)
		require.NoError(t, err)
		assert.Empty(t, visible, row)
	}
	write(otherToken, keepToken)
	tok, err := st.GetAccountAPIToken(f.other, "model")
	require.NoError(t, err)
	assert.Equal(t, "made-up-key-of-the-other", tok.Token)

	// A seed moved from another record, or in clear, signs nothing.
	tenantAccount := raw(accountKeyPrefix + f.tenant)
	otherAccount := raw(accountKeyPrefix + f.other)
	write(accountKeyPrefix+f.other, with(otherAccount, "seed", tenantAccount["seed"]))
	_, err = st.GetAccountKeyPair(f.other)
	assert.Error(t, err)
	write(accountKeyPrefix+f.other, otherAccount)
	_, err = st.GetAccountKeyPair(f.other)
	require.NoError(t, err)

	f.noLeak(t, []string{vaultSecretValue, otherValue, "made-up-key-of-the-tenant", "made-up-key-of-the-other"})
}

// seedsIn counts the strings in b that decode as nkeys seeds.
func seedsIn(b []byte) int {
	n := 0
	for _, m := range seedShape.FindAll(b, -1) {
		if kp, err := nkeys.FromSeed(m); err == nil {
			kp.Wipe()
			n++
		}
	}
	return n
}

// TestPassLeavesNoClearVersion: a store whose seeds were in clear keeps no
// earlier version of them once the start pass has run: not in a backup,
// not in any version Badger still reads, not in the files of the data
// directory.
func TestPassLeavesNoClearVersion(t *testing.T) {
	location := filepath.Join(t.TempDir(), "admin.db")
	st := reopenStore(t, location, nil)
	fillEveryKind(t, st)
	unsealToLegacy(t, st, func(k sealKind) bool { return k == sealSeeds || k == sealIdentityTokens || k == sealOIDC })
	var before bytes.Buffer
	require.NoError(t, st.Store.Backup(&before))
	require.Positive(t, seedsIn(before.Bytes()), "the fixture holds seeds in clear")

	st = reopenStore(t, location, st) // the pass
	var after bytes.Buffer
	require.NoError(t, st.Store.Backup(&after))
	assert.Zero(t, seedsIn(after.Bytes()), "seeds in clear in a backup taken after the pass")

	versions := 0
	require.NoError(t, st.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.AllVersions = true
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Rewind(); it.Valid(); it.Next() {
			if err := it.Item().Value(func(v []byte) error {
				versions += seedsIn(v)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}))
	assert.Zero(t, versions, "seeds in clear in a version the store still reads")

	// A copy loaded from the backup holds none either.
	copied, err := store.NewStore(&store.Options{Location: filepath.Join(t.TempDir(), "copy"), Application: "unit_testing", Component: "admin_store"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = copied.Close() })
	require.NoError(t, copied.Load(bytes.NewReader(after.Bytes())))
	var again bytes.Buffer
	require.NoError(t, copied.Backup(&again))
	assert.Zero(t, seedsIn(again.Bytes()))

	require.NoError(t, st.Close())
	files := 0
	require.NoError(t, filepath.WalkDir(location, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files += seedsIn(b)
		return nil
	}))
	assert.Zero(t, files, "seeds in clear in the data directory")
}
