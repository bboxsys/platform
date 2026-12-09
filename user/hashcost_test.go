package user

import (
	"os"
	"testing"

	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/bcrypt"
)

// productPasswordHashCost is PasswordHashCost as the product has it,
// before TestMain lowers it.
var productPasswordHashCost = PasswordHashCost

// TestMain hashes the tests' passwords at bcrypt.MinCost.
func TestMain(m *testing.M) {
	PasswordHashCost = bcrypt.MinCost
	os.Exit(m.Run())
}

// TestProductPasswordHashCost: the product hashes passwords at cost 12,
// and NewUser hashes at PasswordHashCost.
func TestProductPasswordHashCost(t *testing.T) {
	if productPasswordHashCost != 12 || DefaultPasswordHashCost != 12 {
		t.Fatalf("the product's bcrypt cost is %d (default %d), want 12", productPasswordHashCost, DefaultPasswordHashCost)
	}
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	for _, cost := range []int{bcrypt.MinCost, productPasswordHashCost} {
		PasswordHashCost = cost
		_, up, err := NewUser(&UserConfig{Email: "cost@example.com", Password: "a-password", AccountID: "A"}, kp)
		PasswordHashCost = bcrypt.MinCost
		if err != nil {
			t.Fatal(err)
		}
		got, err := bcrypt.Cost([]byte(up.PasswordHash))
		if err != nil {
			t.Fatal(err)
		}
		if got != cost || up.HashCost != cost {
			t.Errorf("NewUser hashed at %d (recorded %d), want %d", got, up.HashCost, cost)
		}
		if !ValidatePassword(up.PasswordHash, "a-password") {
			t.Errorf("the hash at cost %d does not validate", cost)
		}
	}
}
