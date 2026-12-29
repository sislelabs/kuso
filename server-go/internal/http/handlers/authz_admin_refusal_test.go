package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
)

// r9h A9H-L2: a limited token is refused for its own scope, not for its
// owner's role; blaming the owner steered the agent to the wrong fix.
func TestRefuseAdminOnlyNamesTheTokensLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		scope      *auth.TokenScope
		want, deny string
	}{
		{&auth.TokenScope{Access: auth.AccessDeploy}, "this API token has deploy access", "owner isn't a project admin"},
		{nil, "owner isn't a project admin", "--access full"},
	} {
		w := httptest.NewRecorder()
		ctx := auth.WithClaimsForTest(context.Background(), &auth.Claims{Strategy: "token", Scope: tc.scope})
		refuseAdminOnly(ctx, w, "running SQL")
		if body := w.Body.String(); !strings.Contains(body, tc.want) || strings.Contains(body, tc.deny) {
			t.Errorf("scope %v: %s", tc.scope, body)
		}
	}
}
