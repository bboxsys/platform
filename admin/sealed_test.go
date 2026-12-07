package admin

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVerifySealed: every sealed value of a restored copy of an admin
// store opens with the store's key, none with another, and the report
// and the errors hold no name and no value.
func TestVerifySealed(t *testing.T) {
	f := newVaultFixture(t)
	st := f.as.Store()

	// A vault secret with two versions, an API token, a token stored in
	// clear from before sealing, and two-factor secrets: one enrolled,
	// one pending.
	for range 2 {
		r := f.as_(f.tenantAdmin, f.tenant, "PUT", "/api/v1/secrets/db", map[string]any{"values": map[string]string{"password": vaultSecretValue}}, t)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
	const tokenValue = "sk-verify-sealed-token-value"
	require.NoError(t, st.PutAPIToken(f.tenant, &APIToken{Name: "model", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: tokenValue}))
	plainToken := APIToken{Name: "legacy", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "in-clear-from-before"}
	plainKey, err := plainToken.storeKey()
	require.NoError(t, err)
	require.NoError(t, st.PutScoped(f.other, "apitoken", plainKey, &plainToken))
	seal := func(v string) string {
		sealed, err := st.secrets.seal(v)
		require.NoError(t, err)
		return sealed
	}
	require.NoError(t, st.putTOTP(f.tenant, &totpRecord{UserID: "u1", Secret: seal("totp-secret-one")}))
	require.NoError(t, st.putTOTP(f.other, &totpRecord{UserID: "u2", PendingSecret: seal("totp-secret-two")}))
	require.NoError(t, st.PutScoped(f.other, totpPrefix, "broken", "not a record"))

	key, err := ReadSecretsKey(defaultSecretsKeyPath(st.Location))
	require.NoError(t, err)

	want := SealedReport{
		APITokens:      SealedCount{Sealed: 1, Opened: 1, Plain: 1},
		SecretVersions: SealedCount{Sealed: 2, Opened: 2},
		TOTPSecrets:    SealedCount{Sealed: 2, Opened: 2},
		Unreadable:     1,
	}

	// The running store.
	got, err := VerifySealed(st.Store, key)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, 5, got.Sealed())
	assert.Equal(t, 5, got.Opened())
	assert.Equal(t, 0, got.Failed())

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
	assert.Equal(t, 5, got.Sealed())
	assert.Equal(t, 0, got.Opened())
	assert.Equal(t, 5, got.Failed())
	assert.Equal(t, 1, got.APITokens.Plain, "a value in clear needs no key")

	// A key of the wrong length, and no store.
	_, err = VerifySealed(copied, []byte("short"))
	assert.ErrorIs(t, err, errSecretsKeyLength)
	_, err = VerifySealed(nil, key)
	assert.Error(t, err)

	f.noLeak(t, []string{vaultSecretValue, tokenValue, "totp-secret-one", "totp-secret-two"})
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
