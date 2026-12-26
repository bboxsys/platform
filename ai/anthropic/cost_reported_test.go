package anthropic

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/bboxsys/platform/ai"
)

// withoutReported is u with CostReported cleared, for tests that pin the
// counts and the amount; TestCostReported pins the flag.
func withoutReported(u ai.Usage) ai.Usage {
	u.CostReported = false
	return u
}

// TestCostReported: a cost the gateway answers is reported, zero included
// (an alias priced at nothing on purpose); a usage without the field, or
// with one that is no amount, reports none; and nothing is reported when
// the cost is not read.
func TestCostReported(t *testing.T) {
	gateway := Options{GatewayToken: testToken, GatewayCost: true}
	tests := []struct {
		name  string
		usage string
		opts  Options
		want  bool
	}{
		{"an amount", `{"output_tokens":9,"cost_micros":1234}`, gateway, true},
		{"zero", `{"output_tokens":9,"cost_micros":0}`, gateway, true},
		{"absent", `{"output_tokens":9}`, gateway, false},
		{"null", `{"output_tokens":9,"cost_micros":null}`, gateway, false},
		{"negative", `{"output_tokens":9,"cost_micros":-5}`, gateway, false},
		{"not read", `{"output_tokens":9,"cost_micros":1234}`, Options{GatewayToken: testToken}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := flakyServer(t, 0, deltasStream(tt.usage))
			turn := runTurn(t, srv.URL, tt.opts)
			assert.Equal(t, tt.want, turn.Usage.CostReported)
		})
	}
}
