package admin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/jwt/v2"
)

// The assistant reaches the model gateway (AIOptions.ModelGateway) as a
// service identity of its own: AIServiceName, a service user of the admin
// account, made on first use like every other service identity
// (serviceCredentialsForAccount). The gateway keys a machine's grant by
// its NATS public key, which AIGatewayIdentity returns, so the host grants
// it the messages alias statically (gateway.Options.Grants).
//
// The bearer is not the service's stored token, which never expires, but
// one minted from it for AIGatewayTokenTTL: the same identity, roles and
// permissions, signed with the admin account's key, renewed once less than
// AIGatewayTokenRenew is left. It lives in memory only: never in the
// vault, a log line or a usage record.
const (
	// AIServiceName is the service identity the assistant calls the model
	// gateway as, in the admin account.
	AIServiceName = "admin_assistant"
	// AIGatewayTokenTTL is how long a minted gateway bearer is valid.
	AIGatewayTokenTTL = time.Hour
	// AIGatewayTokenRenew is how long before its expiry a bearer is
	// replaced by a new one.
	AIGatewayTokenRenew = 10 * time.Minute
)

// AIGatewayIdentity returns the NATS public key of the service identity
// the assistant calls the model gateway with when AIOptions.ModelGateway
// leaves Token nil: the AIServiceName service of the admin account,
// created on the first call. A host passes it to the gateway as a static
// grant of the messages alias (gateway.Options.Grants). It needs the
// admin account, so it fails before the admin server has bootstrapped.
func (adminServer *AdminServer) AIGatewayIdentity() (string, error) {
	claims, _, err := adminServer.aiServiceClaims()
	if err != nil {
		return "", err
	}
	return claims.Subject, nil
}

// aiServiceClaims returns the claims of the assistant's service identity
// and its account, creating the identity on first use.
func (adminServer *AdminServer) aiServiceClaims() (*jwt.UserClaims, string, error) {
	accountID := adminServer.AdminAccountID()
	if accountID == "" {
		return nil, "", errors.New("ai: the admin account does not exist yet")
	}
	// Serialized with ServiceCredentials, so two first calls cannot make
	// two identities of the same name.
	adminServer.serviceCredentialsMu.Lock()
	creds, err := adminServer.serviceCredentialsForAccount(accountID, AIServiceName)
	adminServer.serviceCredentialsMu.Unlock()
	if err != nil {
		return nil, "", fmt.Errorf("ai: the assistant's service identity: %w", err)
	}
	claims, err := jwt.DecodeUserClaims(creds.JWT)
	if err != nil || claims.Subject == "" {
		return nil, "", errors.New("ai: the assistant's service identity has no usable token")
	}
	return claims, accountID, nil
}

// mintAIGatewayToken signs a bearer for the assistant's service identity,
// valid from now until expires.
func (adminServer *AdminServer) mintAIGatewayToken(now time.Time) (string, time.Time, error) {
	claims, accountID, err := adminServer.aiServiceClaims()
	if err != nil {
		return "", time.Time{}, err
	}
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return "", time.Time{}, errors.New("ai: the admin account's key is not available")
	}
	expires := now.Add(AIGatewayTokenTTL)
	claims.IssuedAt = now.Unix()
	claims.Expires = expires.Unix()
	token, err := claims.Encode(kp)
	if err != nil {
		return "", time.Time{}, errors.New("ai: signing the gateway token failed")
	}
	return token, expires, nil
}

// aiGatewayTokens caches the minted bearer and renews it before it
// expires. One serves the admin's assistant and the All assistant.
type aiGatewayTokens struct {
	mint func(now time.Time) (string, time.Time, error)
	now  func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func newAIGatewayTokens(mint func(time.Time) (string, time.Time, error)) *aiGatewayTokens {
	return &aiGatewayTokens{mint: mint, now: time.Now}
}

// Token returns the current bearer, minting a new one when there is none
// or less than AIGatewayTokenRenew of it is left. Its errors never carry
// a token.
func (t *aiGatewayTokens) Token(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.token != "" && now.Before(t.expires.Add(-AIGatewayTokenRenew)) {
		return t.token, nil
	}
	token, expires, err := t.mint(now)
	if err != nil {
		return "", err
	}
	t.token, t.expires = token, expires
	return token, nil
}
