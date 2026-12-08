package user

import (
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMintToken: the minted token carries the stored key, roles and
// permissions and expires after the lifetime; the record is unchanged.
func TestMintToken(t *testing.T) {
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	u, _, err := NewUser(&UserConfig{
		Email:       "mint@example.com",
		AccountID:   "ACC",
		Roles:       []string{RoleAdministrator},
		Permissions: &NATSPermissions{PublishAllow: []string{"api.>"}},
	}, kp)
	require.NoError(t, err)
	u.Token = "a stored token of an earlier version"
	storedToken, storedClaims := u.Token, *u.Claims

	before := time.Now()
	tok, err := u.MintToken(kp, 30*time.Minute)
	require.NoError(t, err)
	claims, err := jwt.DecodeUserClaims(tok)
	require.NoError(t, err)
	assert.Equal(t, u.PublicKey, claims.Subject)
	assert.True(t, claims.Tags.Contains(RoleAdministrator))
	assert.Equal(t, jwt.StringList(OwnPublishAllow([]string{"api.>"}, u.PublicKey)), claims.Pub.Allow)
	exp := time.Unix(claims.Expires, 0)
	assert.False(t, exp.Before(before.Add(30*time.Minute).Truncate(time.Second)))
	assert.False(t, exp.After(time.Now().Add(30*time.Minute)))

	assert.Equal(t, storedToken, u.Token, "the stored token is unchanged")
	assert.Equal(t, storedClaims.Expires, u.Claims.Expires)

	_, err = u.MintToken(kp, 0)
	assert.Error(t, err, "no lifetime, no token")
	_, err = (&UserBase{}).MintToken(kp, time.Minute)
	assert.Error(t, err, "no public key, no token")
}
