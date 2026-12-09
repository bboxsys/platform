package natshost

import (
	"os"
	"testing"

	"github.com/bboxsys/platform/user"
	"golang.org/x/crypto/bcrypt"
)

// TestMain hashes the tests' passwords at bcrypt.MinCost; the product's
// cost is checked in package user.
func TestMain(m *testing.M) {
	user.PasswordHashCost = bcrypt.MinCost
	os.Exit(m.Run())
}
