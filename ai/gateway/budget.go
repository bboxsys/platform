package gateway

import (
	"time"

	"github.com/bboxsys/platform/apicontract"
)

// budgetCheck reports whether the caller has spent its budget for the
// day or the month: over is true, period is "daily" or "monthly", and
// retryAfter is the time until that period ends. STUB: replaced by the
// budgets work.
func (s *Server) budgetCheck(c Caller) (over bool, period string, retryAfter time.Duration) {
	return false, "", 0
}

// budgetCharge adds a call's cost to the caller's spend in the current
// day and month. STUB.
func (s *Server) budgetCharge(c Caller, costMicros int64) {}

// addBudgetRoutes registers the budget routes. STUB.
func (s *Server) addBudgetRoutes(handle routeHandle) {}

// budgetOperations describes the budget routes. STUB.
func budgetOperations() []apicontract.Operation { return nil }
