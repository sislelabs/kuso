package handlers

import (
	"context"

	"kuso/server/internal/db"
	"kuso/server/internal/secretflow"
)

// SecretFlowCaller is the request's caller as the secret-flow policy sees it.
func SecretFlowCaller(d *db.DB) *secretflow.Caller {
	return &secretflow.Caller{MayReadSecrets: func(ctx context.Context, project string) bool {
		return callerCanReadSecrets(ctx, d, project)
	}}
}
