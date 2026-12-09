package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVerifySealedCountsEveryKind: every sealed value of a restored copy of
// an admin store opens with the store's key and under its own record, none
// with another key; Legacy, SealVersion and Clear are counted; and the
// report and the errors hold no name and no value.
func TestVerifySealedCountsEveryKind(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()

	// A vault secret with two versions, an API token, two-factor secrets
	// (one enrolled, one pending), an OIDC client secret and a record of a
	// sealed kind that does not parse.
	for range 2 {
		r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": vaultSecretValue}}, t)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
	const tokenValue = "sk-verify-sealed-token-value"
	require.NoError(t, st.PutAPIToken(f.tenant, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: tokenValue}))
	require.NoError(t, st.putTOTP(f.tenant, &totpRecord{UserID: "u1", Secret: sealedTOTP(t, st, f.tenant, "u1", "totp-secret-one")}))
	require.NoError(t, st.putTOTP(f.other, &totpRecord{UserID: "u2", PendingSecret: sealedTOTP(t, st, f.other, "u2", "totp-secret-two")}))
	require.NoError(t, st.PutOIDCConnection(f.other, user.NewOIDCConnection(f.other, "other", "https://idp.example.com", "client", "oidc-secret-value", "https://admin.example.com/cb")))
	require.NoError(t, st.PutScoped(f.other, totpPrefix, "broken", "not a record"))

	key, err := ReadSecretsKey(defaultSecretsKeyPath(st.Location))
	require.NoError(t, err)

	// The seeds: the operator's, every account's and every identity's.
	seeds := 0
	for k := range sealedValues(t, st.Store) {
		if strings.HasSuffix(k, " seed") {
			seeds++
		}
	}
	require.Greater(t, seeds, 5)
	want := SealedReport{
		APITokens:      SealedCount{Sealed: 1, Opened: 1},
		SecretVersions: SealedCount{Sealed: 2, Opened: 2},
		TOTPSecrets:    SealedCount{Sealed: 2, Opened: 2},
		Seeds:          SealedCount{Sealed: seeds, Opened: seeds},
		OIDCSecrets:    SealedCount{Sealed: 1, Opened: 1},
		SealVersion:    sealVersion,
		Unreadable:     1,
	}
	total := 6 + seeds

	// The running store.
	got, err := VerifySealed(st.Store, key)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, total, got.Sealed())
	assert.Equal(t, total, got.Opened())
	assert.Equal(t, 0, got.Failed())
	assert.Equal(t, 0, got.Clear())

	// A restored copy, as a plain store with no key file beside it.
	var backup bytes.Buffer
	require.NoError(t, st.Backup(&backup))
	dir := filepath.Join(t.TempDir(), "restored", "admin.db")
	copied, err := store.NewStore(&store.Options{Location: dir, Application: "unit_testing", Component: "idp_store"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = copied.Close() })
	require.NoError(t, copied.Load(&backup))
	got, err = VerifySealed(copied, key)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.NoFileExists(t, defaultSecretsKeyPath(dir), "no key file is made beside the copy")

	// Another key opens nothing.
	other := make([]byte, secretsKeyLength)
	_, err = rand.Read(other)
	require.NoError(t, err)
	got, err = VerifySealed(copied, other)
	require.NoError(t, err)
	assert.Equal(t, total, got.Sealed())
	assert.Equal(t, 0, got.Opened())
	assert.Equal(t, total, got.Failed())

	// A value moved to another record does not open; a value in clear or
	// enc1 in a sealed store is Clear.
	box, err := newSecretBox(key)
	require.NoError(t, err)
	tenantVersion := store.ScopedKey(f.tenant, secretVersionPrefix, versionKey("db", 1))
	tenantVersion2 := store.ScopedKey(f.tenant, secretVersionPrefix, versionKey("db", 2))
	moved, err := copied.GetOneRaw(tenantVersion2)
	require.NoError(t, err)
	require.NoError(t, copied.PutOneRaw(tenantVersion, moved))
	operator := ""
	require.NoError(t, copied.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{Prefix: operatorKeyPrefix}, func(k string, _ []byte) error { operator = k; return nil })
	}))
	var op map[string]any
	raw, err := copied.GetOneRaw(operator)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &op))
	op["seed"] = "SOMADEUPSEEDINCLEAR"
	require.NoError(t, copied.PutOne(operator, op))
	tokenKey := store.ScopedKey(f.tenant, "apitoken", APITokenAccountOwner+":model")
	var tok map[string]any
	raw, err = copied.GetOneRaw(tokenKey)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &tok))
	tok["token"] = sealLegacy(t, box, tokenValue)
	require.NoError(t, copied.PutOne(tokenKey, tok))
	got, err = VerifySealed(copied, key)
	require.NoError(t, err)
	assert.Equal(t, 1, got.Failed(), "the moved version")
	assert.Equal(t, SealedCount{Sealed: 1, Opened: 1, Legacy: 1}, got.APITokens)
	assert.Equal(t, 1, got.Seeds.Plain)
	assert.Equal(t, 2, got.Clear(), "the seed in clear and the enc1 token")

	// Without the marker, a store that holds enc2 values is no store from
	// before v0.40.0: its values in clear and enc1 are Clear as in a
	// sealed one.
	require.NoError(t, copied.DeleteOneByKey(sealVersionKey))
	got, err = VerifySealed(copied, key)
	require.NoError(t, err)
	assert.Equal(t, 0, got.SealVersion)
	assert.Equal(t, 2, got.Clear(), "the seed in clear and the enc1 token, with no marker")

	// A store from before v0.40.0 (no marker, no enc2 value): only the
	// vault's versions and the two-factor secrets in clear are Clear.
	require.NoError(t, copied.DeleteOneByKey(tenantVersion))
	legacyRewrites := map[string][]byte{}
	require.NoError(t, copied.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(k string, value []byte) error {
			out, err := mapSealedFields(k, value, func(f sealedField, v string) (string, error) {
				if sealFormat(v) != sealedPrefix {
					return v, nil
				}
				plain, err := box.open(v, sealContext{Key: k, Label: f.label})
				if err != nil {
					return "", err
				}
				return sealLegacy(t, box, plain), nil
			})
			if err == nil && string(out) != string(value) {
				legacyRewrites[k] = out
			}
			return nil
		})
	}))
	require.NoError(t, copied.Update(func(tx *store.Tx) error {
		for k, v := range legacyRewrites {
			if err := tx.Put(k, v); err != nil {
				return err
			}
		}
		return nil
	}))
	got, err = VerifySealed(copied, key)
	require.NoError(t, err)
	assert.Equal(t, 0, got.SealVersion)
	assert.Equal(t, got.Sealed(), got.APITokens.Legacy+got.SecretVersions.Legacy+got.TOTPSecrets.Legacy+
		got.Seeds.Legacy+got.IdentityTokens.Legacy+got.OIDCSecrets.Legacy, "no enc2 value is left")
	assert.Equal(t, 0, got.Clear())
	var version map[string]any
	raw, err = copied.GetOneRaw(tenantVersion2)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &version))
	version["sealed"] = `{"password":"planted"}`
	require.NoError(t, copied.PutOne(tenantVersion2, version))
	got, err = VerifySealed(copied, key)
	require.NoError(t, err)
	assert.Equal(t, 1, got.Clear())

	// A key of the wrong length, and no store.
	_, err = VerifySealed(copied, []byte("short"))
	assert.ErrorIs(t, err, errSecretsKeyLength)
	_, err = VerifySealed(nil, key)
	assert.Error(t, err)

	f.noLeak(t, []string{vaultSecretValue, tokenValue, "totp-secret-one", "totp-secret-two", "oidc-secret-value"})
}

// TestBackupCopyHoldsNoKeyInClear (issue 0039): a backup of a running admin
// store, loaded into a plain store, holds every value of a sealed field as
// enc2 alone, no string that decodes as a seed or is a user JWT, and
// nothing a bearer can be signed with without the key.
func TestBackupCopyHoldsNoKeyInClear(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()
	r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": vaultSecretValue}}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	_, _ = f.agentToken(t, f.tenant, "reader")
	_, err := f.as.ServiceCredentials("tenant", "worker")
	require.NoError(t, err)

	var backup bytes.Buffer
	require.NoError(t, st.Backup(&backup))
	dir := filepath.Join(t.TempDir(), "copy", "admin.db")
	copied, err := store.NewStore(&store.Options{Location: dir, Application: "unit_testing", Component: "idp_store"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = copied.Close() })
	require.NoError(t, copied.Load(bytes.NewReader(backup.Bytes())))

	values := sealedValues(t, copied)
	require.NotEmpty(t, values)
	for k, v := range values {
		assert.True(t, strings.HasPrefix(v, sealedPrefix), k)
	}

	// No string anywhere in the copy is a seed or a user JWT.
	var strs []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			strs = append(strs, x)
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	require.NoError(t, copied.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(_ string, value []byte) error {
			var v any
			if json.Unmarshal(value, &v) == nil {
				walk(v)
			}
			return nil
		})
	}))
	require.NotEmpty(t, strs)
	for _, s := range strs {
		_, err := nkeys.FromSeed([]byte(s))
		assert.Error(t, err, "a seed in clear")
		if claims, err := jwt.DecodeUserClaims(s); err == nil {
			t.Errorf("a user JWT in the copy, for %s", claims.Subject)
		}
	}
	assert.False(t, bytes.Contains(backup.Bytes(), []byte(vaultSecretValue)))

	// Without the key the account's seed signs nothing: the copy's account
	// record holds no seed nkeys reads.
	var acct user.Account
	raw, err := copied.GetOneRaw(accountKeyPrefix + f.tenant)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &acct))
	_, err = nkeys.FromSeed([]byte(acct.Seed))
	assert.Error(t, err)
}

// TestReadSecretsKey: the key file is read and never made, and an error
// names neither the path nor what the file holds.
func TestReadSecretsKey(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "secrets.key")
	_, err := ReadSecretsKey(missing)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), dir)
	assert.NoFileExists(t, missing)

	made, err := loadOrCreateSecretsKey(missing)
	require.NoError(t, err)
	got, err := ReadSecretsKey(missing)
	require.NoError(t, err)
	assert.Equal(t, made, got)

	for name, content := range map[string]string{"not-base64": "not a key at all!", "short": "c2hvcnQ="} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		_, err := ReadSecretsKey(path)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), dir)
		assert.NotContains(t, err.Error(), content)
	}
}
