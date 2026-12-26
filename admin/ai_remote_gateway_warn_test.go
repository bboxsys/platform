package admin

import (
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAIRemoteGatewayWarnsOfKeysWithoutURL: gateway keys set while
// ai.gateway_url is not are no error, but one warning names the keys, and
// none of their values, so a misspelled URL key is not silent. With
// nothing set there is no warning.
func TestAIRemoteGatewayWarnsOfKeysWithoutURL(t *testing.T) {
	const keyFile = "/etc/product/private-gateway-key"
	tests := []struct {
		name string
		c    mapConfig
		keys []string
	}{
		{name: "nothing set", c: mapConfig{}},
		{name: "a blank value", c: mapConfig{AIGatewayAliasKey: " "}},
		{name: "a key file alone", c: mapConfig{AIGatewayKeyFileKey: keyFile}, keys: []string{AIGatewayKeyFileKey}},
		{name: "an empty url beside others", c: mapConfig{AIGatewayURLKey: " ", AIGatewayKeyFileKey: keyFile, AIGatewayAliasKey: "claude-opus-5-5"},
			keys: []string{AIGatewayKeyFileKey, AIGatewayAliasKey}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := &logCapture{}
			l := logger.NewLogger("test", "admin").AttachPublisher(logs, "test", 0)
			rg, err := AIRemoteGateway(tt.c, l)
			require.NoError(t, err)
			require.Nil(t, rg)
			// The logger publishes each line from a goroutine of its own.
			if len(tt.keys) == 0 {
				time.Sleep(100 * time.Millisecond)
				assert.NotContains(t, logs.all(), "gateway keys are set")
				return
			}
			require.Eventually(t, func() bool {
				return strings.Contains(logs.all(), "gateway keys are set without "+AIGatewayURLKey)
			}, 5*time.Second, 5*time.Millisecond, "the warning")
			out := logs.all()
			for _, k := range tt.keys {
				assert.Contains(t, out, k)
			}
			assert.NotContains(t, out, keyFile)
			assert.NotContains(t, out, "claude-opus-5-5")
		})
	}
}
