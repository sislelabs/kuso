package handlers

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// requireParent writes a 404 and returns false when project, or service
// within it (when service is non-empty), doesn't exist. List endpoints
// used to answer 200 [] for a typo'd parent, so `kuso build list shop wbe`
// read as "no builds" instead of an error. Other kube errors pass through
// (true): the list call that follows reports them. A nil client skips the
// check, for handlers wired without kube.
func requireParent(ctx context.Context, w http.ResponseWriter, kc *kube.Client, homeNS, project, service string) bool {
	if kc == nil || kc.Dynamic == nil {
		return true
	}
	if homeNS == "" {
		homeNS = "kuso"
	}
	p, err := lookupCR(ctx, kc, kube.GVRProjects, homeNS, project)
	if apierrors.IsNotFound(err) {
		writeErr(w, http.StatusNotFound, "project "+project+" not found")
		return false
	}
	if err != nil || service == "" {
		return true
	}
	ns := homeNS
	if v, _, _ := unstructured.NestedString(p.Object, "spec", "namespace"); v != "" {
		ns = v
	}
	short := kube.ServiceShort(project, service)
	if _, err := lookupCR(ctx, kc, kube.GVRServices, ns, project+"-"+short); apierrors.IsNotFound(err) {
		writeErr(w, http.StatusNotFound, "service "+project+"/"+short+" not found")
		return false
	}
	return true
}

// lookupCR reads from the informer cache when it's synced (these checks
// run on every poll of a list endpoint), else from the API server.
func lookupCR(ctx context.Context, kc *kube.Client, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if kc.Cache != nil {
		if u, found, ok := kc.Cache.GetCR(gvr, ns, name); ok {
			if !found {
				return nil, apierrors.NewNotFound(gvr.GroupResource(), name)
			}
			return u, nil
		}
	}
	return kc.Dynamic.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
}

// projectMissing reports that no project has this name. The cache is asked
// first; it can lag behind a project created a moment ago. False when it
// can't tell.
func projectMissing(ctx context.Context, kc *kube.Client, homeNS, project string) bool {
	if kc == nil || kc.Dynamic == nil {
		return false
	}
	if homeNS == "" {
		homeNS = "kuso"
	}
	if _, err := lookupCR(ctx, kc, kube.GVRProjects, homeNS, project); !apierrors.IsNotFound(err) {
		return false
	}
	_, err := kc.GetKusoProject(ctx, homeNS, project)
	return apierrors.IsNotFound(err)
}

// outlivesProject are the reads of what a deleted project leaves behind.
var outlivesProject = []string{
	"/api/projects/{project}/addons/{addon}/backups",
	"/api/projects/{project}/revisions/{id}",
}

// RefuseMissingProject answers 404 to a read of a project that does not
// exist, which most handlers would answer with an empty list. Only to callers
// whose role would let them read it: to anyone else the handler gives the
// refusal an existing project gives them.
func RefuseMissingProject(kc *kube.Client, homeNS string, dbConn *db.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := chi.URLParam(r, "project")
			if r.Method != http.MethodGet || project == "" {
				next.ServeHTTP(w, r)
				return
			}
			route := chi.RouteContext(r.Context()).RoutePattern()
			if !slices.ContainsFunc(outlivesProject, func(p string) bool { return route == p || strings.HasPrefix(route, p+"/") }) &&
				callerSeesProject(r.Context(), dbConn, project) && projectMissing(r.Context(), kc, homeNS, project) {
				writeErr(w, http.StatusNotFound, "project "+project+" not found")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func callerSeesProject(ctx context.Context, dbConn *db.DB, project string) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return false
	}
	if auth.CallerIsInstanceAdmin(claims) {
		return true
	}
	if dbConn == nil {
		return false
	}
	tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
	return err == nil && auth.CallerProjectRole(claims, tenancy, project) != ""
}
