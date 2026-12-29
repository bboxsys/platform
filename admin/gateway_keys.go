package admin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/dgraph-io/badger/v4"
)

// GatewayKeyVault is the model gateway's key vault (gateway.KeyVault) over
// the admin store: an upstream's API key is an account-scoped API token of
// resource type ai.ResourceTypeUpstream in the gateway's account, sealed
// like every other. It lives here because only the process that hosts the
// admin store may unseal it. Keys are read on every call, so a key entered
// on the console's Credentials page applies at once.
type GatewayKeyVault struct {
	store     *Store
	accountID string
	bearers   *APITokenResolver
}

var _ gateway.KeyVault = (*GatewayKeyVault)(nil)

// NewGatewayKeyVault returns the vault of the gateway whose account is
// accountID, normally the admin account.
func NewGatewayKeyVault(store *Store, accountID string) *GatewayKeyVault {
	return &GatewayKeyVault{store: store, accountID: accountID, bearers: NewAPITokenResolver(store)}
}

// Key returns the key stored under name. A credential that is not there or
// holds no key is gateway.ErrNoKey; one of another resource type is
// gateway.ErrKeyType. Errors name the credential, never its value.
func (v *GatewayKeyVault) Key(ctx context.Context, name string) (string, error) {
	key, _, err := v.KeyUntil(ctx, name)
	return key, err
}

// KeyUntil is Key with the time a minted key expires: zero for a stored one,
// and for one whose provider names no expiry.
func (v *GatewayKeyVault) KeyUntil(ctx context.Context, name string) (key string, expires time.Time, err error) {
	token, err := v.lookup(name)
	if err != nil {
		return "", time.Time{}, err
	}
	if token == nil {
		return "", time.Time{}, fmt.Errorf("credential %q: %w", name, gateway.ErrNoKey)
	}
	if token.Metadata.ResourceType != ai.ResourceTypeUpstream {
		return "", time.Time{}, fmt.Errorf("credential %q: %w", name, gateway.ErrKeyType)
	}
	key, expires, err = v.bearers.BearerUntil(ctx, v.accountID, token)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("credential %q: the key could not be resolved", name)
	}
	if key == "" {
		return "", time.Time{}, fmt.Errorf("credential %q: %w", name, gateway.ErrNoKey)
	}
	return key, expires, nil
}

// Import stores value under name: it creates an ai_upstream credential
// when there is none and replaces the sealed value when it differs. A
// credential of that name with another resource type is refused with
// gateway.ErrKeyType.
func (v *GatewayKeyVault) Import(_ context.Context, name, value string) error {
	if value == "" {
		return fmt.Errorf("credential %q: %w", name, gateway.ErrNoKey)
	}
	token, err := v.lookup(name)
	if err != nil {
		return err
	}
	now := time.Now()
	if token == nil {
		token = &APIToken{
			Name:      name,
			Type:      APITokenTypeBearer,
			Scope:     APITokenScopeAccount,
			Metadata:  APITokenMetadata{ResourceType: ai.ResourceTypeUpstream},
			CreatedAt: now,
		}
	} else {
		if token.Metadata.ResourceType != ai.ResourceTypeUpstream {
			return fmt.Errorf("credential %q: %w", name, gateway.ErrKeyType)
		}
		if token.Token == value && token.AuthMode() == APITokenAuthModeStatic {
			return nil
		}
	}
	token.Token = value
	token.UpdatedAt = now
	if token.Metadata.Tags != nil {
		delete(token.Metadata.Tags, APITokenAuthModeTag)
	}
	if err := v.store.PutAPIToken(v.accountID, token); err != nil {
		return fmt.Errorf("credential %q: the key could not be stored", name)
	}
	return nil
}

// lookup reads the account-scoped token; nil without an error when there
// is none.
func (v *GatewayKeyVault) lookup(name string) (*APIToken, error) {
	if v == nil || v.store == nil {
		return nil, errors.New("gateway key vault: no admin store")
	}
	if !ValidateAPITokenName(name) {
		return nil, fmt.Errorf("gateway key vault: %w", ErrInvalidAPITokenName)
	}
	token, err := v.store.GetAccountAPIToken(v.accountID, name)
	if errors.Is(err, badger.ErrKeyNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("credential %q could not be read", name)
	}
	return token, nil
}
