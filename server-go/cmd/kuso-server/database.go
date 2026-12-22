package main

import (
	"context"

	"kuso/server/internal/db"
	"kuso/server/internal/serverstate"
)

// useDatabase stores the opened database and flags one newer than this binary.
func (cp *controlPlane) useDatabase(database *db.DB) {
	cp.database = database
	logger := cp.logger
	if ahead, err := cp.database.SchemaAhead(context.Background()); err != nil {
		logger.Warn("db: schema version check", "err", err)
	} else if ahead != "" {
		logger.Error("db: schema is newer than this server; verify it still reads its tables", "problem", ahead)
		serverstate.SetSchemaAhead(ahead)
	}
	// Log search/storage shares the main Postgres DB now. Keep the
	// `*db.LogDB` shim so callers that took the log-DB type continue
	// to compile; it's a thin alias around *db.DB.
	cp.logDB = cp.database.AsLogDB()
}
