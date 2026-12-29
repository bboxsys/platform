package user

import (
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/bboxsys/platform/internal/natsnonce"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrUserPasswordNotSupplied = errors.New("no password supplied for user")
	ErrUsernamePasswordInvalid = errors.New("username and password combination invalid")
	USER_KINDS                 = []string{
		"user",
		"service",
		"agent",
	}
	USER_META_KEYS = []string{
		"email",
		"name",
		"hostId",
	}
)

// For logging activity of admin and user
type Activity struct {
	ID               string    `json:"id"`
	LastIP           net.IP    `json:"last_ip"`
	LastIPv4         string    `json:"last_ipv4"`
	Active           bool      `json:"active"`
	LoginCount       int       `json:"login_count"`
	FailedLoginCount int       `json:"failed_login_count"`
	LastFailedLogin  time.Time `json:"last_failed_login"`
	// FirstFailedLogin is the first failure of the current count's window
	// (client.LoginFailureWindow); zero when nothing is counted.
	FirstFailedLogin time.Time `json:"first_failed_login,omitzero"`
	Locked           bool      `json:"locked"`
	LockedAt         time.Time `json:"locked_at"`
	LoggedIn         bool      `json:"loggedin"`
	LastLogin        time.Time `json:"last_login"`
	LastActivity     time.Time `json:"last_activity"`
}

func (activity *Activity) Update(a Activity) error {
	if a.LastIP != nil {
		activity.LastIP = a.LastIP
	}
	if a.LastIPv4 != "" {
		activity.LastIPv4 = a.LastIPv4
	}
	activity.Active = a.Active
	activity.LoginCount = activity.LoginCount + a.LoginCount
	activity.FailedLoginCount = activity.FailedLoginCount + a.FailedLoginCount
	if !a.LastFailedLogin.IsZero() {
		activity.LastFailedLogin = a.LastFailedLogin
	}
	if a.Locked {
		activity.Locked = true
	}
	if !a.LockedAt.IsZero() {
		activity.LockedAt = a.LockedAt
	}
	activity.LoggedIn = a.LoggedIn
	activity.LastLogin = a.LastLogin
	activity.LastActivity = time.Now()
	return nil
}

// ////////////////////////////////////////////////////////////////////////////////////////
// UserBase
// ////////////////////////////////////////////////////////////////////////////////////////
type UserConfig struct {
	Email     string   `json:"email"`
	FirstName string   `json:"firstname"`
	LastName  string   `json:"lastname"`
	Password  string   `json:"password"`
	Roles     []string `json:"roles"`
	AccountID string   `json:"account_id"`
	Name      string   `json:"name"`
	HostID    string   `json:"host_id"`
	Hostname  string   `json:"hostname"`
	// Permissions are the NATS subjects the identity may use. What nil
	// means depends on the JWT minted from it: unrestricted for a service
	// session inside the admin's process and for an administrator; the
	// identity's own subjects for an agent, a service's credentials file
	// and a user without the administrator role (permissions.go).
	Permissions *NATSPermissions `json:"permissions,omitempty"`
}

// UserBase is what users, agents and services have in common. No signed
// JWT is kept in it: whoever needs one gets one minted with an expiry
// (MintToken, IssueToken).
type UserBase struct {
	ID        string          `json:"id"`
	CreatedAt time.Time       `json:"created_at"`
	Roles     []string        `json:"roles"`
	PublicKey string          `json:"publicKey"`
	Claims    *jwt.UserClaims `json:"claims"`
	// Token is the JWT earlier versions stored with the identity, without
	// an expiry. Nothing writes it any more, and the admin clears it from
	// every stored record at its start.
	Token     string `json:"token"`
	Seed      string `json:"seed"`
	AccountID string `json:"account_id"`
	// Permissions are the NATS subject permissions written into the
	// identity's JWT, as UserConfig.Permissions describes.
	Permissions *NATSPermissions `json:"permissions,omitempty"`
	// TokensValidAfter is the identity's not-before, in Unix seconds: a
	// token issued (iat) before it is refused. 0 is never set. A token
	// issued in the same second passes, so a route that revokes and then
	// signs can answer a fresh token.
	TokensValidAfter int64 `json:"tokens_valid_after,omitempty"`
}

func (userBase *UserBase) New(signingKeyPair nkeys.KeyPair) error {
	userBase.CreatedAt = time.Now()
	kp, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	publicKey, err := kp.PublicKey()
	if err != nil {
		return err
	}
	userBase.PublicKey = publicKey
	userBase.Claims = jwt.NewUserClaims(publicKey)
	for _, role := range userBase.Roles {
		userBase.Claims.Tags.Add(role)
	}
	userBase.Permissions.apply(userBase.Claims)
	// Encoding fills the claims' issuer and issue time; the token itself
	// is not kept.
	if _, err := userBase.Claims.Encode(signingKeyPair); err != nil {
		return err
	}
	seed, err := kp.Seed()
	if err != nil {
		return err
	}
	userBase.Seed = string(seed)
	return nil
}

// Reissue rewrites the claims from the current Roles and Permissions,
// signed with the account key, keeping the identity's nkey. No token is
// kept: the next one minted carries the new claims.
func (userBase *UserBase) Reissue(signingKeyPair nkeys.KeyPair) error {
	if userBase.PublicKey == "" {
		return errors.New("user: cannot reissue a token without a public key")
	}
	claims := jwt.NewUserClaims(userBase.PublicKey)
	for _, role := range userBase.Roles {
		claims.Tags.Add(role)
	}
	userBase.Permissions.apply(claims)
	if _, err := claims.Encode(signingKeyPair); err != nil {
		return err
	}
	userBase.Claims = claims
	userBase.Token = ""
	return nil
}

// IssueToken signs a new token for the identity's nkey from its current
// Roles and the given permissions (nil for none), expiring at expires (no
// expiry when zero). The stored Token and Claims are left as they are.
func (userBase *UserBase) IssueToken(signingKeyPair nkeys.KeyPair, permissions *NATSPermissions, expires time.Time) (string, error) {
	if userBase.PublicKey == "" {
		return "", errors.New("user: cannot issue a token without a public key")
	}
	claims := userBase.claimsFor(permissions)
	if !expires.IsZero() {
		claims.Expires = expires.Unix()
	}
	return claims.Encode(signingKeyPair)
}

// claimsFor are the claims IssueToken signs: the identity's current Roles
// and the given permissions.
func (userBase *UserBase) claimsFor(permissions *NATSPermissions) *jwt.UserClaims {
	claims := jwt.NewUserClaims(userBase.PublicKey)
	for _, role := range userBase.Roles {
		claims.Tags.Add(role)
	}
	permissions.apply(claims)
	return claims
}

// AccessVersion is AccessVersion of the JWT IssueToken would sign now with
// the given permissions.
func (userBase *UserBase) AccessVersion(permissions *NATSPermissions) string {
	return AccessVersion(userBase.claimsFor(permissions))
}

// MintToken signs a new token for the identity's nkey, as Reissue writes
// one (its roles as tags, its permissions), that expires ttl from now. The
// stored Token and Claims are left as they are.
func (userBase *UserBase) MintToken(signingKeyPair nkeys.KeyPair, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", errors.New("user: a minted token needs a lifetime")
	}
	return userBase.IssueToken(signingKeyPair, userBase.Permissions, time.Now().Add(ttl))
}

// MintUserToken is MintToken for a user: the JWT carries
// UserSessionPermissions, so a user without a publish allow list still
// publishes on no log or AI usage subject, and for a user without the
// administrator role MemberSessionPermissions, so it hears its own inbox
// and nothing meant for others.
func (userBase *UserBase) MintUserToken(signingKeyPair nkeys.KeyPair, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		return "", errors.New("user: a minted token needs a lifetime")
	}
	return userBase.IssueToken(signingKeyPair, userBase.userPermissions(), time.Now().Add(ttl))
}

// boundPermissions let a NATS client that presents the JWT do nothing.
var boundPermissions = &NATSPermissions{PublishDeny: []string{">"}, SubscribeDeny: []string{">"}}

// MintBoundToken signs a token for the identity's nkey that is good at one
// service alone: its Audience is audience, and only a service that calls
// itself so takes it (ValidateBoundToken). It carries the identity's roles,
// no right on NATS, and expires at expires. The stored Token and Claims are
// left as they are.
func (userBase *UserBase) MintBoundToken(signingKeyPair nkeys.KeyPair, audience string, expires time.Time) (string, error) {
	if userBase.PublicKey == "" {
		return "", errors.New("user: cannot issue a token without a public key")
	}
	if audience == "" || !expires.After(time.Now()) {
		return "", errors.New("user: a token for one service needs its name and a lifetime")
	}
	claims := userBase.claimsFor(boundPermissions)
	claims.Audience = audience
	claims.Expires = expires.Unix()
	return claims.Encode(signingKeyPair)
}

// userPermissions are the permissions of a user's JWT, by its roles.
func (userBase *UserBase) userPermissions() *NATSPermissions {
	if HasRole(userBase.Roles, RoleAdministrator) {
		return UserSessionPermissions(userBase.Permissions)
	}
	return MemberSessionPermissions(userBase.Permissions, userBase.PublicKey)
}

// MintToken of a User is MintUserToken.
func (u *User) MintToken(signingKeyPair nkeys.KeyPair, ttl time.Duration) (string, error) {
	return u.MintUserToken(signingKeyPair, ttl)
}

// ////////////////////////////////////////////////////////////////////////////////////////
// User
// ////////////////////////////////////////////////////////////////////////////////////////
type User struct {
	UserBase
	Email string `json:"email"`
	// Groups are the groups the user's identity provider named at the
	// user's last federated sign-in (the connection's groups claim), as
	// they were written there. They are replaced at every such sign-in and
	// empty for a user who never signed in through a provider. Nothing is
	// authorized by them: that is Roles, which the connection maps from
	// them. The assistant's budgets give a group's members an allowance
	// (ai/budget, ScopeGroup).
	Groups          []string          `json:"groups,omitempty"`
	FirstName       string            `json:"firstname"`
	LastName        string            `json:"lastname"`
	OAuthProvider   string            `json:"oauth_provider,omitempty"`   // OAuth provider name (e.g., "google")
	OAuthSubject    string            `json:"oauth_subject,omitempty"`    // OAuth provider's unique identifier
	Picture         string            `json:"picture,omitempty"`          // Profile picture URL from OAuth
	ProfilePhoto    string            `json:"profile_photo,omitempty"`    // Base64-encoded thumbnail photo (max 128x128)
	ThemePreference string            `json:"theme_preference,omitempty"` // UI theme: "system", "dark", or "light"
	Preferences     map[string]string `json:"preferences,omitempty"`      // Generic key-value user preferences
}

// For roles will use user.Claims.Tags.Add(p ...string)
func NewUser(userConfig *UserConfig, signingKeyPair nkeys.KeyPair) (*User, *UserPassword, error) {
	user := User{
		Email:     userConfig.Email,
		FirstName: userConfig.FirstName,
		LastName:  userConfig.LastName,
	}
	user.ID = fmt.Sprintf("%v:%v", userConfig.AccountID, userConfig.Email)
	user.Roles = userConfig.Roles
	user.AccountID = userConfig.AccountID
	user.Permissions = userConfig.Permissions

	userPassword := UserPassword{}
	if userConfig.Password != "" {
		userPassword.HashCost = PasswordHashCost
		userPassword.PasswordHash = PasswordHashAndSalt(userConfig.Password, userPassword.HashCost)
		userPassword.ID = user.ID
	}
	err := user.New(signingKeyPair)
	if err != nil {
		return &user, &userPassword, err
	}
	return &user, &userPassword, nil
}

// OAuthUserConfig contains configuration for creating an OAuth user
type OAuthUserConfig struct {
	Email         string   `json:"email"`
	FirstName     string   `json:"firstname"`
	LastName      string   `json:"lastname"`
	Roles         []string `json:"roles"`
	AccountID     string   `json:"account_id"`
	OAuthProvider string   `json:"oauth_provider"`
	OAuthSubject  string   `json:"oauth_subject"`
	Picture       string   `json:"picture"`
	// Groups are the groups the provider's token names, as it names them:
	// NewOAuthUser cleans them (CleanGroups).
	Groups []string `json:"groups,omitempty"`
}

// NewOAuthUser creates a new user from OAuth without password
// OAuth users get NATS nkeys just like local users
func NewOAuthUser(config *OAuthUserConfig, signingKeyPair nkeys.KeyPair) (*User, error) {
	user := User{
		Email:         config.Email,
		FirstName:     config.FirstName,
		LastName:      config.LastName,
		OAuthProvider: config.OAuthProvider,
		OAuthSubject:  config.OAuthSubject,
		Picture:       config.Picture,
		Groups:        CleanGroups(config.Groups),
	}
	user.ID = fmt.Sprintf("%v:%v", config.AccountID, config.Email)
	user.Roles = config.Roles
	user.AccountID = config.AccountID

	err := user.New(signingKeyPair)
	if err != nil {
		return &user, err
	}
	return &user, nil
}

func (user *User) GetID() string {
	return user.ID
}

// SetRoles replaces the user's roles and re-syncs the role tags carried in the
// user's JWT claims so that a subsequently minted token reflects the new roles.
// Federated (OIDC) login uses this to make the IdP authoritative over roles.
func (user *User) SetRoles(roles []string) {
	user.Roles = roles
	if user.Claims != nil {
		user.Claims.Tags = jwt.TagList{}
		for _, role := range roles {
			user.Claims.Tags.Add(role)
		}
	}
}

func (user *User) CreateToken(tokenValidMinutes int, keyPair nkeys.KeyPair) (Token, error) {
	return NewUserToken(user, tokenValidMinutes, keyPair)
}

func (user *User) NATSCreds(seed string) nats.Option {
	return func(o *nats.Options) error {
		userCB := func() (string, error) {
			return user.Token, nil
		}
		sigCB := func(nonce []byte) ([]byte, error) {
			kp, err := nkeys.FromSeed([]byte(seed))
			if err != nil {
				return nil, err
			}
			defer kp.Wipe()
			return natsnonce.Sign(kp, nonce)
		}
		o.UserJWT = userCB
		o.SignatureCB = sigCB
		return nil
	}
}

// DefaultPasswordHashCost is the bcrypt cost of every password the
// platform stores.
const DefaultPasswordHashCost = 12

// PasswordHashCost is the bcrypt cost NewUser and the admin's password
// change hash a password with: DefaultPasswordHashCost. It is a variable
// for tests alone, which set it to bcrypt.MinCost in a TestMain, before
// any test runs, to keep the race detector's runs short; a product never
// changes it.
var PasswordHashCost = DefaultPasswordHashCost

// User password hash and salt.
type UserPassword struct {
	ID           string `json:"id"`
	PasswordHash string `json:"passwordhash"`
	HashCost     int    `json:"hashcost"`
}

// Bcrypt salts the password. Store the cost as well.
// otherwise: returns salt, passwordHash.
func PasswordHashAndSalt(password string, hashCost int) string {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), hashCost)
	if err != nil {
		return ""
	}
	return string(hash)
}

// Passwords should not be sent - will only send bcrypt of password and compared.
func ValidatePassword(hashedPassword, password string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(hashedPassword), []byte(password))
	if err != nil {
		return false
	}
	return true
}

type Token struct {
	Type    jwt.ClaimType `json:"type"`
	Subject string        `json:"subject"`
	Token   string        `json:"token"`
}

func (token *Token) String() string {
	return token.Token
}

// privateKey is the issuing account
// Leaving privateKey as interface{} today for future changes
func NewUserToken(user *User, minutesValid int, keyPair nkeys.KeyPair) (Token, error) {
	expires := time.Now().Add(time.Minute * time.Duration(minutesValid))
	// This is the public key of the user
	user.Claims.Expires = expires.Unix()
	publicKey, err := keyPair.PublicKey()
	if err != nil {
		return Token{}, err
	}
	user.Claims.IssuerAccount = publicKey
	user.userPermissions().apply(user.Claims)
	tokenString, err := user.Claims.Encode(keyPair)
	if err != nil {
		return Token{}, err
	}
	return Token{
		Type:    user.Claims.Type,
		Subject: user.Claims.Subject,
		Token:   tokenString,
	}, nil
}

// ValidateUserToken checks a token as a bearer that is good everywhere: its
// signature, its issuer (publicKey) and its lifetime. A token made for one
// service (MintBoundToken) is refused; who takes one asks
// ValidateBoundToken.
func ValidateUserToken(tokenString string, publicKey string) (*UserClaims, error) {
	claims, err := ValidateBoundToken(tokenString, publicKey)
	if err != nil {
		return nil, err
	}
	if claims.Audience != "" {
		return nil, ErrTokenBound
	}
	return claims, nil
}

// ErrTokenBound is ValidateUserToken's error for a token that was made for
// one service.
var ErrTokenBound = errors.New("jwt is made for one service")

// ValidateBoundToken is ValidateUserToken that takes a token made for one
// service as well: the claims' Audience names it, and the caller must
// compare it with its own. "" is a token good everywhere.
func ValidateBoundToken(tokenString string, publicKey string) (*UserClaims, error) {
	claims, err := DecodeUserClaims(tokenString)
	if err != nil {
		return nil, err
	}
	if claims.Issuer != publicKey {
		return nil, errors.New("jwt issuer does not match")
	}
	// jwt.DecodeUserClaims verifies the signature but not the token lifetime,
	// so enforce expiry and not-before here. Without this a leaked bearer
	// token would remain valid indefinitely until the account key is rotated.
	now := time.Now().Unix()
	if claims.Expires > 0 && now >= claims.Expires {
		return nil, errors.New("jwt is expired")
	}
	if claims.NotBefore > 0 && now < claims.NotBefore {
		return nil, errors.New("jwt is not yet valid")
	}
	return claims, nil
}
