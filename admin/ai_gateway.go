package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/jwt/v2"
)

// The assistant reaches the model gateway (AIOptions.ModelGateway) as a
// service identity of its own: AIServiceName, a service user of the admin
// account, made on first use like every other service identity
// (serviceCredentialsForAccount). The gateway keys a machine's grant by
// its NATS public key, which AIGatewayIdentity returns, so the host grants
// it the aliases it offers statically (gateway.Options.Grants).
//
// The bearer is the JWT of a ServiceSession of that identity, opened on
// first use and closed with the assistant: minted for ServiceJWTLifetime
// and renewed at half of it. It lives in memory only: never in the vault,
// a log line or a usage record.
const (
	// AIServiceName is the service identity the assistant calls the model
	// gateway as, in the admin account.
	AIServiceName = "admin_assistant"
)

// AIGatewayIdentity returns the NATS public key of the service identity
// the assistant calls the model gateway with when AIOptions.ModelGateway
// leaves Token nil: the AIServiceName service of the admin account,
// created on the first call. A host passes it to the gateway as a static
// grant of the aliases offered (gateway.Options.Grants). It needs the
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

// aiGatewayToken is the assistant's bearer for the model gateway: the
// current JWT of its identity's ServiceSession, opened on the first call.
// Its errors never carry a token.
func (adminServer *AdminServer) aiGatewayToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	adminServer.aiSessionMu.Lock()
	session := adminServer.aiSession
	if session == nil {
		accountID := adminServer.AdminAccountID()
		if accountID == "" {
			adminServer.aiSessionMu.Unlock()
			return "", errors.New("ai: the admin account does not exist yet")
		}
		var err error
		session, err = adminServer.newAccountServiceSession(accountID, accountID, AIServiceName)
		if err != nil {
			adminServer.aiSessionMu.Unlock()
			return "", fmt.Errorf("ai: the assistant's service identity: %w", err)
		}
		adminServer.aiSession = session
	}
	adminServer.aiSessionMu.Unlock()
	return session.Token()
}

// closeAISession stops the renewals of the assistant's gateway identity.
func (adminServer *AdminServer) closeAISession() {
	adminServer.aiSessionMu.Lock()
	session := adminServer.aiSession
	adminServer.aiSession = nil
	adminServer.aiSessionMu.Unlock()
	if session != nil {
		session.Close()
	}
}
