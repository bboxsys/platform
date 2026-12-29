package admin

import (
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
)

// TestALogLevelMustBeNamed: a body without a level is a 400 and changes
// nothing. zerolog takes "" for its "no level", which writes nothing.
func TestALogLevelMustBeNamed(t *testing.T) {
	level := zerolog.GlobalLevel()
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	f := newVaultFixture(t)
	put := func(body any) int {
		return f.as_(f.super, f.adminAccount, http.MethodPut, "/api/v1/config/loglevel", body, t).status
	}
	assert.Equal(t, http.StatusOK, put(map[string]any{"level": "warn"}))
	assert.Equal(t, zerolog.WarnLevel, zerolog.GlobalLevel())
	for name, body := range map[string]any{
		"nothing": map[string]any{}, "empty": map[string]any{"level": ""}, "null": map[string]any{"level": nil},
		"its number": map[string]any{"level": "6"}, "no level there is": map[string]any{"level": "loud"},
	} {
		assert.Equal(t, http.StatusBadRequest, put(body), name)
		assert.Equal(t, zerolog.WarnLevel, zerolog.GlobalLevel(), name)
	}
	assert.Equal(t, http.StatusOK, put(map[string]any{"level": "debug"}))
	assert.Equal(t, zerolog.DebugLevel, zerolog.GlobalLevel())
}
