package supervisor

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsReady(t *testing.T) {
	rs := NewSupervisor().Register("x")
	assert.False(t, rs.IsReady())
	rs.SetReady()
	assert.True(t, rs.IsReady())
	rs.Done()
	assert.False(t, rs.IsReady(), "a routine that ended by itself is not ready")
}
