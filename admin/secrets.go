package admin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// secretsKeyFileName is created next to the admin store (in the parent of the
// store location) on first run when no key is supplied. It is 0600 and holds
// the base64-encoded 32-byte AES key that seals stored secrets.
const secretsKeyFileName = "secrets.key"

// secretsKeyLength is the AES-256 key size.
const secretsKeyLength = 32

// sealedPrefix marks a value sealed with its record's identity as
// associated data (enc2). Every write seals this way.
const sealedPrefix = "enc2:"

// legacySealedPrefix marks a value sealed before v0.40.0 with no associated
// data (enc1). Only the start pass (sealAtRest) and VerifySealed open it.
const legacySealedPrefix = "enc1:"

// sealAssociatedData begins the associated data of every enc2 value.
const sealAssociatedData = "bbox-seal/2"

var (
	errSecretsKeyLength = fmt.Errorf("secrets key must be %d bytes", secretsKeyLength)
	// errNotSealed is a value in clear, or sealed as enc1, where an enc2
	// value belongs.
	errNotSealed = errors.New("the value is not sealed")
	// errSealUnknown is a value sealed in a format this platform does not
	// know (an enc prefix other than enc1 and enc2).
	errSealUnknown = errors.New("the value is sealed in an unknown format")
	// errSealOpen is a sealed value the key does not open under its record.
	errSealOpen = errors.New("the value does not open")
)

// sealContext is what a sealed value is bound to: the record's full store
// key, as it was read or written, and the label of the field. A value
// moved to another record, account or field does not open.
type sealContext struct {
	Key   string
	Label string
}

func (at sealContext) associatedData() []byte {
	return []byte(sealAssociatedData + "\x00" + at.Key + "\x00" + at.Label)
}

// sealFormat is the enc prefix of value ("enc1:", "enc2:", "enc7:"), or ""
// for a value in clear.
func sealFormat(value string) string {
	if !strings.HasPrefix(value, "enc") {
		return ""
	}
	i := 3
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
	}
	if i == 3 || i >= len(value) || value[i] != ':' {
		return ""
	}
	return value[:i+1]
}

// secretBox seals and opens short secrets with AES-256-GCM.
type secretBox struct {
	aead cipher.AEAD
}

func newSecretBox(key []byte) (*secretBox, error) {
	if len(key) != secretsKeyLength {
		return nil, errSecretsKeyLength
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &secretBox{aead: aead}, nil
}

// seal encrypts plain as enc2, bound to at. An empty string stays empty so
// "no secret" survives a round trip as "no secret".
func (b *secretBox) seal(plain string, at sealContext) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plain), at.associatedData())
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

// open decrypts an enc2 value sealed for at. A value in clear or enc1 is
// errNotSealed, another enc prefix errSealUnknown; an empty value is
// empty. Errors name the label and the kind, never the key or the value.
func (b *secretBox) open(value string, at sealContext) (string, error) {
	if value == "" {
		return "", nil
	}
	switch sealFormat(value) {
	case sealedPrefix:
	case "", legacySealedPrefix:
		return "", fmt.Errorf("sealed %s: %w", at.Label, errNotSealed)
	default:
		return "", fmt.Errorf("sealed %s: %w", at.Label, errSealUnknown)
	}
	plain, err := b.decrypt(strings.TrimPrefix(value, sealedPrefix), at.associatedData())
	if err != nil {
		return "", fmt.Errorf("sealed %s: %w", at.Label, errSealOpen)
	}
	return plain, nil
}

// openLegacy opens an enc1 value and passes a value in clear through, as
// open did before v0.40.0. Only the start pass and VerifySealed call it.
func (b *secretBox) openLegacy(value string) (string, error) {
	switch sealFormat(value) {
	case "":
		return value, nil
	case legacySealedPrefix:
	default:
		return "", errSealUnknown
	}
	plain, err := b.decrypt(strings.TrimPrefix(value, legacySealedPrefix), nil)
	if err != nil {
		return "", errSealOpen
	}
	return plain, nil
}

func (b *secretBox) decrypt(encoded string, associated []byte) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	nonceSize := b.aead.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("sealed secret is too short")
	}
	plain, err := b.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], associated)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// readSecretsKeyFile reads the base64 key at path. A missing file is an
// error that wraps os.ErrNotExist.
func readSecretsKeyFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("secrets key %s: %w", path, err)
	}
	if len(key) != secretsKeyLength {
		return nil, fmt.Errorf("secrets key %s: %w", path, errSecretsKeyLength)
	}
	return key, nil
}

// createSecretsKey writes a new random key (0600) at path.
func createSecretsKey(path string) ([]byte, error) {
	key := make([]byte, secretsKeyLength)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if err := os.WriteFile(path, []byte(encoded), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

// loadOrCreateSecretsKey reads the base64 key at path, generating and writing
// one (0600) if the file does not exist. NewStore creates a key only for a
// store that holds no sealed value (sealState); this is for tests.
func loadOrCreateSecretsKey(path string) ([]byte, error) {
	key, err := readSecretsKeyFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return createSecretsKey(path)
	}
	return key, err
}

// defaultSecretsKeyPath puts the key file beside the store directory.
func defaultSecretsKeyPath(storeLocation string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(storeLocation)), secretsKeyFileName)
}
