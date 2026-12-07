package admin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bboxsys/store"
)

// SealedCount counts the sealed values of one kind in a store.
type SealedCount struct {
	// Sealed is how many values are sealed.
	Sealed int `json:"sealed"`
	// Opened is how many of them the key opened.
	Opened int `json:"opened"`
	// Plain is how many values are stored in clear, from before sealing;
	// they need no key.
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
	// Unreadable is how many records of those kinds do not parse; no
	// value of theirs was looked at.
	Unreadable int `json:"unreadable"`
}

// Sealed is the number of sealed values of every kind.
func (r SealedReport) Sealed() int {
	return r.APITokens.Sealed + r.SecretVersions.Sealed + r.TOTPSecrets.Sealed
}

// Opened is the number of sealed values the key opened.
func (r SealedReport) Opened() int {
	return r.APITokens.Opened + r.SecretVersions.Opened + r.TOTPSecrets.Opened
}

// Failed is the number of sealed values the key did not open.
func (r SealedReport) Failed() int {
	return r.Sealed() - r.Opened()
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
// and reports how many opened: the secrets of API tokens, the versions of
// the vault's secrets and the two-factor secrets, in every account. It is
// how a restored copy of an admin store is shown to be readable with the
// key kept for it, before anything depends on it.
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
	// check counts one stored value: sealed and opening, sealed and not,
	// or in clear. An empty value is no secret at all.
	check := func(c *SealedCount, value string) {
		switch {
		case value == "":
		case !strings.HasPrefix(value, sealedPrefix):
			c.Plain++
		default:
			c.Sealed++
			if _, err := box.open(value); err == nil {
				c.Opened++
			}
		}
	}
	err = st.View(func(tx *store.Tx) error {
		return tx.Scan(store.ScanOptions{}, func(key string, value []byte) error {
			// Scoped records are {accountID}:{prefix}:{key}.
			parts := strings.SplitN(key, ":", 3)
			if len(parts) != 3 {
				return nil
			}
			switch parts[1] {
			case "apitoken":
				var rec struct {
					Token string `json:"token"`
				}
				if json.Unmarshal(value, &rec) != nil {
					report.Unreadable++
					return nil
				}
				check(&report.APITokens, rec.Token)
			case secretVersionPrefix:
				var rec secretVersionRecord
				if json.Unmarshal(value, &rec) != nil {
					report.Unreadable++
					return nil
				}
				check(&report.SecretVersions, rec.Sealed)
			case totpPrefix:
				var rec totpRecord
				if json.Unmarshal(value, &rec) != nil {
					report.Unreadable++
					return nil
				}
				check(&report.TOTPSecrets, rec.Secret)
				check(&report.TOTPSecrets, rec.PendingSecret)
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
