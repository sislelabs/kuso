package handlers_test

import (
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	httphandlers "kuso/server/internal/http/handlers"
)

// openHandlerTestDB is dbtest.Open with the global rate limiter reset: login
// and OAuth start otherwise answer 429 once earlier tests spent the budget.
func openHandlerTestDB(t *testing.T) *db.DB {
	t.Helper()
	httphandlers.ResetRateLimiterForTesting()
	return dbtest.Open(t)
}
