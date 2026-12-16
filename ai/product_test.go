package ai

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestProductSystemNamesTheProduct checks the default prompt's product: the
// one given, DefaultProduct when none is, and the service's Product option.
func TestProductSystemNamesTheProduct(t *testing.T) {
	caller := Caller{AccountID: "ACCT", UserID: "alice"}
	assert.Contains(t, ProductSystem("Acme", caller), "You are the assistant built into this Acme control plane. ")
	assert.Equal(t, DefaultSystem(caller), ProductSystem("", caller))
	assert.Equal(t, DefaultSystem(caller), ProductSystem("  ", caller))
	assert.Contains(t, DefaultSystem(caller), "this "+DefaultProduct+" control plane")

	s := &Service{opts: ServiceOptions{Product: "Acme"}}
	assert.Contains(t, s.system(context.Background(), caller), "this Acme control plane")
	s = &Service{}
	assert.Contains(t, s.system(context.Background(), caller), "this "+DefaultProduct+" control plane")
}
