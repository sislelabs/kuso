package handlers

import (
	"context"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/secretflow"
)

// SecretFlowCaller is the request's caller as the secret-flow policy sees it.
func SecretFlowCaller(d *db.DB, productionAddons func(context.Context, string) (map[string]bool, error)) *secretflow.Caller {
	return &secretflow.Caller{
		MayReadSecrets: func(ctx context.Context, project string) bool {
			return callerCanReadSecrets(ctx, d, project)
		},
		Production: func(ctx context.Context, project string) auth.ProductionChange {
			claims, ok := auth.ClaimsFromContext(ctx)
			if !ok {
				return auth.ProductionAny
			}
			return claims.ProductionChange(project)
		},
		ProductionAddons: productionAddons,
		Limited: func(ctx context.Context) bool {
			claims, _ := auth.ClaimsFromContext(ctx)
			return claims.ProductionLimited()
		},
	}
}
