package admin

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMarkerRemovedRefusesPlantedCredential: a sealed store with its
// seal_version removed and a credential key in clear is no store from
// before v0.40.0. VerifySealed counts the key in Clear(), and NewStore
// refuses the store instead of sealing the key as the credential's own.
func TestMarkerRemovedRefusesPlantedCredential(t *testing.T) {
	root := t.TempDir()
	location := filepath.Join(root, "admin.db")
	st := reopenStore(t, location, nil)
	account := fillEveryKind(t, st)

	tokenKey := store.ScopedKey(account, "apitoken", APITokenAccountOwner+":model")
	m := rawRecord(t, st, tokenKey)
	m["token"] = "made-up-planted-key"
	require.NoError(t, st.PutOne(tokenKey, m))
	require.NoError(t, st.Update(func(tx *store.Tx) error { return tx.Delete(sealVersionKey) }))

	secretsKey, err := ReadSecretsKey(filepath.Join(root, secretsKeyFileName))
	require.NoError(t, err)
	report, err := VerifySealed(st.Store, secretsKey)
	require.NoError(t, err)
	assert.Equal(t, 0, report.SealVersion)
	assert.Equal(t, 1, report.APITokens.Plain)
	assert.Equal(t, 1, report.Clear(), "the credential key in clear")

	require.NoError(t, st.Close())
	open := func() error {
		st, err := NewStore(&AdminStoreOptions{Location: location, Application: "unit_testing", Component: "admin_store"})
		if err == nil {
			_ = st.Close()
		}
		return err
	}
	assert.ErrorIs(t, open(), errSealUnmarked)
	// Nothing was written: the store is refused again.
	assert.ErrorIs(t, open(), errSealUnmarked)
}

// TestStartPassCutShortResumes: a pass that sealed part of a store and
// stopped before its marker leaves seal_started, and the next start
// finishes it. A seal_started the key does not open is refused.
func TestStartPassCutShortResumes(t *testing.T) {
	root := t.TempDir()
	location := filepath.Join(root, "admin.db")
	st := reopenStore(t, location, nil)
	account := fillEveryKind(t, st)
	want := openedValues(t, st)
	unsealToLegacy(t, st, func(k sealKind) bool { return k == sealSeeds })

	// The pass cut short: seal_started, and one record sealed as enc2.
	check, err := st.secrets.seal(sealStartedCheck, sealStartedContext)
	require.NoError(t, err)
	require.NoError(t, st.PutOne(sealStartedKey, sealStartedRecord{Check: check}))
	tokenKey := store.ScopedKey(account, "apitoken", APITokenAccountOwner+":model")
	raw, err := st.GetOneRaw(tokenKey)
	require.NoError(t, err)
	out, err := mapSealedFields(tokenKey, []byte(raw), func(f sealedField, v string) (string, error) {
		plain, err := st.secrets.openLegacy(v)
		if err != nil {
			return "", err
		}
		return st.secrets.seal(plain, sealContext{Key: tokenKey, Label: f.label})
	})
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error { return tx.Put(tokenKey, out) }))

	st = reopenStore(t, location, st)
	assert.Equal(t, want, openedValues(t, st), "every value reads back unchanged")
	version, err := readSealVersion(st.Store)
	require.NoError(t, err)
	assert.Equal(t, sealVersion, version)
	_, err = st.GetOneRaw(sealStartedKey)
	assert.Error(t, err, "seal_started goes with the marker's write")

	// A seal_started that does not open with the key is refused.
	unsealToLegacy(t, st, func(sealKind) bool { return false })
	forged, err := json.Marshal(sealStartedRecord{Check: sealedPrefix + "AAAA"})
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error { return tx.Put(sealStartedKey, forged) }))
	require.NoError(t, st.Close())
	_, err = NewStore(&AdminStoreOptions{Location: location, Application: "unit_testing", Component: "admin_store"})
	assert.ErrorIs(t, err, errSealWrongKey)
}
