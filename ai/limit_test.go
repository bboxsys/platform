package ai

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLimitErrorSentence(t *testing.T) {
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		err  LimitError
		want string
	}{
		{"a user's day", LimitError{Scope: LimitScopeUser, Period: LimitPeriodDay, LimitMicros: 5_000_000, RetryAt: at},
			"your daily assistant budget of $5.00 is spent; it is available again at 2026-12-27 00:00 UTC"},
		{"an account's month", LimitError{Scope: LimitScopeAccount, Period: LimitPeriodMonth, LimitMicros: 250_500_000, RetryAt: at},
			"this account's monthly assistant budget of $250.50 is spent; it is available again at 2026-12-27 00:00 UTC"},
		{"small amounts keep their decimals", LimitError{Scope: LimitScopeUser, Period: LimitPeriodDay, LimitMicros: 1_250, RetryAt: at},
			"your daily assistant budget of $0.00125 is spent; it is available again at 2026-12-27 00:00 UTC"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, tt.err.Error()) })
	}
}

func TestGatewayCallerHeaders(t *testing.T) {
	ctx := WithRunSession(WithCaller(context.Background(), Caller{AccountID: "ACCT", UserID: "UABC", Bearer: "secret-bearer"}), "sess-1")
	assert.Equal(t, map[string]string{HeaderGatewayAccount: "ACCT", HeaderGatewayUser: "UABC", HeaderGatewaySession: "sess-1"}, GatewayCallerHeaders(ctx))

	// A value a header cannot carry is left out, never altered; nothing
	// set gives no header.
	odd := WithCaller(context.Background(), Caller{AccountID: "line\nbreak", UserID: " UABC "})
	assert.Equal(t, map[string]string{HeaderGatewayUser: "UABC"}, GatewayCallerHeaders(odd))
	assert.Empty(t, GatewayCallerHeaders(context.Background()))
}
