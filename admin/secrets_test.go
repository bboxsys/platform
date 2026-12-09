package admin

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sealLegacy seals plain as v0.39.0 did: enc1, no associated data.
func sealLegacy(t testing.TB, box *secretBox, plain string) string {
	t.Helper()
	nonce := make([]byte, box.aead.NonceSize())
	_, err := rand.Read(nonce)
	require.NoError(t, err)
	return legacySealedPrefix + base64.RawStdEncoding.EncodeToString(box.aead.Seal(nonce, nonce, []byte(plain), nil))
}

func testBox(t testing.TB) *secretBox {
	t.Helper()
	key := make([]byte, secretsKeyLength)
	_, err := rand.Read(key)
	require.NoError(t, err)
	box, err := newSecretBox(key)
	require.NoError(t, err)
	return box
}

// TestSealBindsTheRecord: an enc2 value opens only under the key and the
// label it was sealed for, and open takes nothing but enc2.
func TestSealBindsTheRecord(t *testing.T) {
	box := testBox(t)
	const value = "made-up-sealed-document"
	at := sealContext{Key: "AONE:secretversion:db:00000001", Label: "sealed"}
	sealed, err := box.seal(value, at)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(sealed, sealedPrefix))
	assert.NotContains(t, sealed, value)

	plain, err := box.open(sealed, at)
	require.NoError(t, err)
	assert.Equal(t, value, plain)

	for name, other := range map[string]sealContext{
		"another version": {Key: "AONE:secretversion:db:00000002", Label: "sealed"},
		"another secret":  {Key: "AONE:secretversion:api:00000001", Label: "sealed"},
		"another account": {Key: "ATWO:secretversion:db:00000001", Label: "sealed"},
		"another kind":    {Key: "AONE:apitoken:account:db", Label: "token"},
		"another label":   {Key: at.Key, Label: "token"},
	} {
		_, err := box.open(sealed, other)
		assert.ErrorIs(t, err, errSealOpen, name)
	}

	// A middle character changed does not open.
	mid := len(sealedPrefix) + (len(sealed)-len(sealedPrefix))/2
	flip := byte('A')
	if sealed[mid] == 'A' {
		flip = 'B'
	}
	changed := sealed[:mid] + string(flip) + sealed[mid+1:]
	_, err = box.open(changed, at)
	assert.ErrorIs(t, err, errSealOpen)

	// An empty value round-trips as empty.
	empty, err := box.seal("", at)
	require.NoError(t, err)
	assert.Empty(t, empty)
	plain, err = box.open("", at)
	require.NoError(t, err)
	assert.Empty(t, plain)

	// open refuses clear, enc1 and a format it does not know; openLegacy
	// reads the first two and refuses enc2 and the unknown one.
	legacy := sealLegacy(t, box, value)
	_, err = box.open("in-clear", at)
	assert.ErrorIs(t, err, errNotSealed)
	_, err = box.open(legacy, at)
	assert.ErrorIs(t, err, errNotSealed)
	_, err = box.open("enc3:AAAA", at)
	assert.ErrorIs(t, err, errSealUnknown)
	plain, err = box.openLegacy(legacy)
	require.NoError(t, err)
	assert.Equal(t, value, plain)
	plain, err = box.openLegacy("in-clear")
	require.NoError(t, err)
	assert.Equal(t, "in-clear", plain)
	_, err = box.openLegacy(sealed)
	assert.ErrorIs(t, err, errSealUnknown)
	_, err = box.openLegacy("enc3:AAAA")
	assert.ErrorIs(t, err, errSealUnknown)

	// Errors name the label and the kind, never the key or the value.
	_, err = box.open(sealed, sealContext{Key: "ATWO:secretversion:private-name:00000001", Label: "sealed"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "private-name")
	assert.NotContains(t, err.Error(), value)
	assert.Contains(t, err.Error(), "sealed")
}

func TestSealFormat(t *testing.T) {
	for value, want := range map[string]string{
		"":              "",
		"in-clear":      "",
		"enc":           "",
		"enc:x":         "",
		"enc1":          "",
		"encx:":         "",
		"enc1:x":        "enc1:",
		"enc2:":         "enc2:",
		"enc12:x":       "enc12:",
		"SUAMADEUPSEED": "",
	} {
		assert.Equal(t, want, sealFormat(value), value)
	}
}
