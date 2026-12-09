package admin

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bboxsys/store"
)

// SealedCount counts the sealed values of one kind in a store.
type SealedCount struct {
	// Sealed is how many values are sealed, enc1 and enc2.
	Sealed int `json:"sealed"`
	// Opened is how many of them the key opened: an enc2 value with its
	// record's identity, an enc1 value without.
	Opened int `json:"opened"`
	// Legacy is how many values are sealed as enc1, from before v0.40.0;
	// they are counted in Sealed too.
	Legacy int `json:"legacy"`
	// Plain is how many values are stored in clear; they need no key. A
	// value under another spelling of its field's name (the same name
	// under case folding) is counted here too, whatever it holds: it is
	// not sealed where the field is, and its record is Unreadable.
	Plain int `json:"plain"`
}

// SealedReport is what VerifySealed found: counts, never a name or a
// value.
type SealedReport struct {
	// APITokens are the secrets of API tokens, model, embedding and
	// upstream credentials among them.
	APITokens SealedCount `json:"api_tokens"`
	// SecretVersions are the versions of the vault's secrets, each one
	// sealed document.
	SecretVersions SealedCount `json:"secret_versions"`
	// TOTPSecrets are two-factor secrets, pending enrolments included.
	TOTPSecrets SealedCount `json:"totp_secrets"`
	// Seeds are the signing seeds of the operator, the accounts, and the
	// users, services and agents.
	Seeds SealedCount `json:"seeds"`
	// IdentityTokens are the tokens stored with users, services and
	// agents (none since v0.39.0 cleared them).
	IdentityTokens SealedCount `json:"identity_tokens"`
	// OIDCSecrets are the client secrets of OIDC connections.
	OIDCSecrets SealedCount `json:"oidc_secrets"`
	// SealVersion is the store's seal_version marker, 0 without one (a
	// store from before v0.40.0).
	SealVersion int `json:"seal_version"`
	// Unreadable is how many records of those kinds do not parse; no
	// value of theirs was looked at.
	Unreadable int `json:"unreadable"`
}

func (r SealedReport) counts() []SealedCount {
	return []SealedCount{r.APITokens, r.SecretVersions, r.TOTPSecrets, r.Seeds, r.IdentityTokens, r.OIDCSecrets}
}

func (r *SealedReport) count(k sealKind) *SealedCount {
	switch k {
	case sealSeeds:
		return &r.Seeds
	case sealIdentityTokens:
		return &r.IdentityTokens
	case sealAPITokens:
		return &r.APITokens
	case sealSecretVersions:
		return &r.SecretVersions
	case sealTOTP:
		return &r.TOTPSecrets
	default:
		return &r.OIDCSecrets
	}
}

// Sealed is the number of sealed values of every kind.
func (r SealedReport) Sealed() int {
	n := 0
	for _, c := range r.counts() {
		n += c.Sealed
	}
	return n
}

// Opened is the number of sealed values the key opened.
func (r SealedReport) Opened() int {
	n := 0
	for _, c := range r.counts() {
		n += c.Opened
	}
	return n
}

// Failed is the number of sealed values the key did not open.
func (r SealedReport) Failed() int {
	return r.Sealed() - r.Opened()
}

// Clear is the number of values in clear where a sealed one belongs. In a
// store sealed at rest (SealVersion 2) that is every value in clear or
// enc1, of every kind. In a store from before v0.40.0 (no marker) it is
// the vault's versions and the two-factor secrets in clear only: such a
// store holds seeds in clear and enc1 values by design. A store without the
// marker that holds any value sealed in a format after enc1 is not one from
// before v0.40.0, and is counted as a sealed one: only a start pass cut
// short leaves such a value without the marker, and no backup holds one.
func (r SealedReport) Clear() int {
	legacy := 0
	for _, c := range r.counts() {
		legacy += c.Legacy
	}
	if r.SealVersion >= sealVersion || r.Sealed() > legacy {
		n := 0
		for _, c := range r.counts() {
			n += c.Plain + c.Legacy
		}
		return n
	}
	return r.SecretVersions.Plain + r.TOTPSecrets.Plain
}

// ReadSecretsKey reads the key that seals an admin store's secrets from
// the file the store keeps it in (AdminStoreOptions.SecretsKeyFile, else
// secrets.key beside the store). Unlike the store it never creates the
// file. Its errors name the fault, never the path or the content.
func ReadSecretsKey(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, errors.New("secrets key: the file is not there")
	case err != nil:
		return nil, errors.New("secrets key: the file could not be read")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, errors.New("secrets key: the file does not hold a key")
	}
	if len(key) != secretsKeyLength {
		return nil, fmt.Errorf("secrets key: %w", errSecretsKeyLength)
	}
	return key, nil
}

// VerifySealed opens every sealed value of an admin store with secretsKey
// and reports how many opened, per kind: the seeds of the operator, the
// accounts and every identity, the tokens stored with identities, the
// secrets of API tokens, the versions of the vault's secrets, the
// two-factor secrets and the OIDC client secrets, in every account. Each
// enc2 value is opened with the associated data of the key it was scanned
// at, so a value moved to another record does not open. It is how a
// restored copy of an admin store is shown to be readable with the key
// kept for it, before anything depends on it.
//
// st is a plain store on an admin store's data: VerifySealed reads only,
// and neither reads nor creates a key file. Nothing it opens leaves the
// call, and neither the report nor the error holds a name or a value. The
// error is a key of the wrong length or a store that cannot be read; a
// value that does not open is counted, not an error.
func VerifySealed(st *store.Store, secretsKey []byte) (SealedReport, error) {
	var report SealedReport
	if st == nil {
		return report, errors.New("verify sealed: no store")
	}
	box, err := newSecretBox(secretsKey)
	if err != nil {
		return report, fmt.Errorf("verify sealed: %w", err)
	}
	version, err := readSealVersion(st)
	if err != nil {
		return report, errors.New("verify sealed: the seal version does not read")
	}
	report.SealVersion = version
	err = st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			if sealedFieldsOf(key) == nil {
				return nil
			}
			for _, f := range sealedAliases(key, value) {
				report.count(f.kind).Plain++
			}
			_, err := mapSealedFields(key, value, func(f sealedField, v string) (string, error) {
				c := report.count(f.kind)
				switch sealFormat(v) {
				case "":
					c.Plain++
				case sealedPrefix:
					c.Sealed++
					if _, err := box.open(v, sealContext{Key: key, Label: f.label}); err == nil {
						c.Opened++
					}
				case legacySealedPrefix:
					c.Sealed++
					c.Legacy++
					if _, err := box.openLegacy(v); err == nil {
						c.Opened++
					}
				default:
					// A format this platform does not know never opens.
					c.Sealed++
				}
				return v, nil
			})
			if err != nil {
				report.Unreadable++
			}
			return nil
		})
	})
	if err != nil {
		// A store error names keys at most; none is passed on.
		return report, errors.New("verify sealed: the store could not be read")
	}
	return report, nil
}
