package openai

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
	gateway := Options{GatewayToken: gatewayToken, GatewayCost: true}
	tests := []struct {
		name  string
		usage string
		opts  Options
		want  bool
	}{
		{"an amount", usageOf(`,"cost_micros":1234`), gateway, true},
		{"zero", usageOf(`,"cost_micros":0`), gateway, true},
		{"absent", usageOf(""), gateway, false},
		{"null", usageOf(`,"cost_micros":null`), gateway, false},
		{"negative", usageOf(`,"cost_micros":-5`), gateway, false},
		{"not read", usageOf(`,"cost_micros":1234`), Options{GatewayToken: gatewayToken}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := newServer(t, answer(tt.usage))
			p, err := New(ai.Credential{Endpoint: srv.URL + "/v1", Model: "a"}, tt.opts)
			require.NoError(t, err)
			assert.Equal(t, tt.want, ask(t, context.Background(), p).Usage.CostReported)
		})
	}
}
