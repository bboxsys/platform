package admin

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/bboxsys/store"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawRecord reads the record at key as a map.
func rawRecord(t *testing.T, st *Store, key string) map[string]any {
	t.Helper()
	v, err := st.GetOneRaw(key)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(v), &m))
	return m
}

// renamed is m with field removed and its value v written under alias,
// a spelling of the field's JSON name that differs only in case.
func renamed(m map[string]any, field, alias string, v any) map[string]any {
	out := map[string]any{}
	for k, x := range m {
		if k != field {
			out[k] = x
		}
	}
	out[alias] = v
	return out
}

// TestClearValueUnderCasedFieldNameIsRefused: encoding/json fills a struct
// field from a key equal to its name under case folding, so a record that
// holds a sealed field under such a spelling is refused at its read, as a
// value in clear is.
func TestClearValueUnderCasedFieldNameIsRefused(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	r := f.as_(f.otherAdmin, f.other, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": "made-up-value"}}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	reader, bearer := f.agentToken(t, f.other, "reader")
	require.Equal(t, http.StatusOK, f.as_(f.otherAdmin, f.other, "PUT", "/api/v1/secrets/db/grants/"+reader.PublicKey, map[string]any{}, t).status)
	read := func() vaultReply { return f.do(t, bearer, f.other, "GET", "/api/v1/secrets/db/value", nil) }
	require.Equal(t, http.StatusOK, read().status)

	key := store.ScopedKey(f.other, secretVersionPrefix, versionKey("db", 1))
	keep := rawRecord(t, st, key)
	require.NoError(t, st.PutOne(key, renamed(keep, "sealed", "Sealed", `{"password":"planted"}`)))

	got := read()
	assert.Equal(t, http.StatusInternalServerError, got.status, "a clear value under \"Sealed\" is answered: %s", got.body)
	assert.NotContains(t, string(got.body), "planted")
}

// TestCasedFieldNameIsRefusedAndCounted: a credential key and an account
// seed under another spelling of their field's name resolve nothing, and
// VerifySealed counts each in Clear().
func TestCasedFieldNameIsRefusedAndCounted(t *testing.T) {
	root := t.TempDir()
	location := filepath.Join(root, "admin.db")
	st := reopenStore(t, location, nil)
	account := fillEveryKind(t, st)

	tokenKey := store.ScopedKey(account, "apitoken", APITokenAccountOwner+":model")
	require.NoError(t, st.PutOne(tokenKey, renamed(rawRecord(t, st, tokenKey), "token", "Token", "made-up-planted-key")))
	planted, err := nkeys.CreateAccount()
	require.NoError(t, err)
	plantedSeed, err := planted.Seed()
	require.NoError(t, err)
	accountKey := accountKeyPrefix + account
	require.NoError(t, st.PutOne(accountKey, renamed(rawRecord(t, st, accountKey), "seed", "SEED", string(plantedSeed))))

	tok, err := st.GetAccountAPIToken(account, "model")
	if assert.Error(t, err, "a clear credential key under \"Token\" resolves") {
		assert.Nil(t, tok)
	} else {
		assert.NotEqual(t, "made-up-planted-key", tok.Token, "the planted key is the credential's")
	}
	kp, err := st.GetAccountKeyPair(account)
	if assert.Error(t, err, "a clear seed under \"SEED\" signs") {
		_ = kp
	} else {
		pub, _ := kp.PublicKey()
		wantPub, _ := planted.PublicKey()
		assert.NotEqual(t, wantPub, pub, "the planted seed is the account's key pair")
	}

	secretsKey, err := ReadSecretsKey(filepath.Join(root, secretsKeyFileName))
	require.NoError(t, err)
	report, err := VerifySealed(st.Store, secretsKey)
	require.NoError(t, err)
	assert.Equal(t, sealVersion, report.SealVersion)
	assert.Equal(t, 1, report.APITokens.Plain, "the token under \"Token\"")
	assert.Equal(t, 1, report.Seeds.Plain, "the seed under \"SEED\"")
	assert.Equal(t, 2, report.Clear())
	assert.Equal(t, 2, report.Unreadable)
}
