package admin

import (
	"net/http"
	"os"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// productPasswordHashCost is user.PasswordHashCost as the product has it,
// before TestMain lowers it.
var productPasswordHashCost = user.PasswordHashCost

// TestMain hashes the tests' passwords at bcrypt.MinCost (0121): at the
// product's cost the race detector spends most of the package's time in
// bcrypt.
func TestMain(m *testing.M) {
	user.PasswordHashCost = bcrypt.MinCost
	os.Exit(m.Run())
}

// TestPasswordHashCost: the product's cost is 12, and the admin hashes a
// user's password, at creation and at a change, at user.PasswordHashCost.
func TestPasswordHashCost(t *testing.T) {
	assert.Equal(t, 12, productPasswordHashCost, "the product's bcrypt cost")
	f := newVaultFixture(t)
	st := f.as.Store()
	cost := func() int {
		up, err := st.GetUserPassword(f.tenant, f.member.user.ID)
		require.NoError(t, err)
		c, err := bcrypt.Cost([]byte(up.PasswordHash))
		require.NoError(t, err)
		assert.Equal(t, c, up.HashCost)
		return c
	}
	assert.Equal(t, user.PasswordHashCost, cost(), "at creation")
	r := f.as_(f.member, f.tenant, "PUT", "/api/v1/users/me/password", map[string]string{"current_password": "pw", "new_password": "a-new-password"}, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.Equal(t, user.PasswordHashCost, cost(), "at a change")
}
