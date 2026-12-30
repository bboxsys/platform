package admin

import "github.com/bboxsys/platform/admin/client"

// The middleware, context helpers, tenant notifications, and service
// endpoint types live in the client package so that services which only
// validate tokens do not import the admin server. They are re-exported here
// so code written against the original single package keeps compiling.

type (
	Auth                      = client.Auth
	AuthConfig                = client.AuthConfig
	AuthContextKey            = client.AuthContextKey
	ID                        = client.ID
	IDConfig                  = client.IDConfig
	IDContextKey              = client.IDContextKey
	IdentityStore             = client.IdentityStore
	IdentityLookup            = client.IdentityLookup
	KeyLookup                 = client.KeyLookup
	KeyResolver               = client.KeyResolver
	APIKey                    = client.APIKey
	CapabilityLookup          = client.CapabilityLookup
	IdentityName              = client.IdentityName
	ManagedAgent              = client.ManagedAgent
	ManagedAgentState         = client.ManagedAgentState
	ManagedAgentRemoval       = client.ManagedAgentRemoval
	AgentReport               = client.AgentReport
	RenewProof                = client.RenewProof
	ServiceConfiguration      = client.ServiceConfiguration
	ServiceCredentials        = client.ServiceCredentials
	StepUpState               = client.StepUpState
	StepUpRefusal             = client.StepUpRefusal
	LockedError               = client.LockedError
	ServiceEndpoint           = client.ServiceEndpoint
	ServiceEndpoints          = client.ServiceEndpoints
	EndpointHealth            = client.EndpointHealth
	TenantCreatedNotification = client.TenantCreatedNotification
	TenantUpdatedNotification = client.TenantUpdatedNotification
	TenantDeletedNotification = client.TenantDeletedNotification
)

const (
	APIKeyPrefix         = client.APIKeyPrefix
	SubjectTenantCreated = client.SubjectTenantCreated
	SubjectTenantUpdated = client.SubjectTenantUpdated
	SubjectTenantDeleted = client.SubjectTenantDeleted

	IdentityKindUser    = client.IdentityKindUser
	IdentityKindAgent   = client.IdentityKindAgent
	IdentityKindService = client.IdentityKindService
	IdentityKindUnknown = client.IdentityKindUnknown

	CapabilityIdentitiesResolve = client.CapabilityIdentitiesResolve
	CapabilityAgentsManage      = client.CapabilityAgentsManage
	CapabilityGatewayKeys       = client.CapabilityGatewayKeys
	CapabilityGatewayRead       = client.CapabilityGatewayRead
)

var (
	NewAuth                     = client.NewAuth
	NewID                       = client.NewID
	AccountIDFromContext        = client.AccountIDFromContext
	UserIDFromContext           = client.UserIDFromContext
	AccountPublicKeyFromContext = client.AccountPublicKeyFromContext
	ValidTokenFromContext       = client.ValidTokenFromContext
	ClaimsFromContext           = client.ClaimsFromContext
	NoAuthFromContext           = client.NoAuthFromContext
	ValidBasicAuthFromContext   = client.ValidBasicAuthFromContext
	ReadOnlyFromContext         = client.ReadOnlyFromContext
	APIKeyFromContext           = client.APIKeyFromContext
	IsAPIKey                    = client.IsAPIKey
	BearerCredential            = client.BearerCredential
	EndpointKinds               = client.EndpointKinds
	InKind                      = client.InKind
	NewServiceEndpoint          = client.NewServiceEndpoint
	ENDPOINT_KINDS              = client.ENDPOINT_KINDS
	ValidCapability             = client.ValidCapability
	RenewProofMessage           = client.RenewProofMessage
	ErrAgentNameTaken           = client.ErrAgentNameTaken
	ErrAgentNotManaged          = client.ErrAgentNotManaged
	ErrSignInUnavailable        = client.ErrSignInUnavailable
	ErrIdentitiesUnavailable    = client.ErrIdentitiesUnavailable
	ErrNoAccount                = client.ErrNoAccount
)
