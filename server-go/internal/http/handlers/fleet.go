package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// visibleProjectNames returns the existing projects the caller may view,
// sorted: requireProjectAccess for an endpoint that answers for every
// project at once. It applies the token scope and writes the error
// response itself when it returns false.
func visibleProjectNames(ctx context.Context, w http.ResponseWriter, kc *kube.Client, homeNS string, dbConn *db.DB, logger *slog.Logger) ([]string, bool) {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	allowed := func(string) bool { return true }
	if !auth.CallerIsInstanceAdmin(claims) {
		if dbConn == nil {
			writeErr(w, http.StatusForbidden, "forbidden")
			return nil, false
		}
		tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
		if err != nil {
			logger.Error("visible projects: tenancy", "user", claims.UserID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return nil, false
		}
		allowed = func(p string) bool {
			return roleAtLeast(auth.CallerProjectRole(claims, tenancy, p), db.ProjectRoleViewer)
		}
	}
	all, err := projectNames(ctx, kc, homeNS)
	if err != nil {
		logger.Error("visible projects: list", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return nil, false
	}
	out := make([]string, 0, len(all))
	for _, p := range all {
		if allowed(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, true
}

// projectNames lists the project CRs by name, without decoding them when
// the informer is warm.
func projectNames(ctx context.Context, kc *kube.Client, homeNS string) ([]string, error) {
	if homeNS == "" {
		homeNS = "kuso"
	}
	var out []string
	if kc.Cache != nil {
		if items, ok := kc.Cache.ListFromCacheShared(kube.GVRProjects, homeNS, labels.Everything()); ok {
			for _, u := range items {
				out = append(out, u.GetName())
			}
			return out, nil
		}
	}
	list, err := kc.Dynamic.Resource(kube.GVRProjects).Namespace(homeNS).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		out = append(out, list.Items[i].GetName())
	}
	return out, nil
}
