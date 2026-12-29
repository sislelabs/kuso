package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

type probeProjects map[string][2]string // project -> {default repo, service repo}

func (p probeProjects) List(context.Context) ([]kube.KusoProject, error) {
	var out []kube.KusoProject
	for name, r := range p {
		out = append(out, kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: r[0]}}})
	}
	return out, nil
}

func (p probeProjects) ListServices(_ context.Context, project string) ([]kube.KusoService, error) {
	return []kube.KusoService{{Spec: kube.KusoServiceSpec{Repo: &kube.KusoRepoRef{URL: p[project][1]}}}}, nil
}

// S-3: a viewer may ask the instance-wide App about their own projects'
// repos only.
func TestRepoProbeNeedsARepoOfYourProject(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "probe-viewer", "p1", db.ProjectRoleViewer)
	h := &GithubHandler{DB: d, Logger: discardLogger(), Projects: probeProjects{
		"p1": {"https://github.com/acme/web.git", "git@github.com:acme/api"},
		"p2": {"https://github.com/acme/secret", "https://github.com/other/x"},
	}}
	viewer := &auth.Claims{UserID: "probe-viewer"}
	creator := &auth.Claims{UserID: "c", Permissions: []string{string(auth.PermProjectsCreate)}}
	for _, c := range []struct {
		who         *auth.Claims
		owner, repo string
		want        bool
	}{
		{viewer, "acme", "web", true},
		{viewer, "Acme", "API", true},
		{viewer, "acme", "secret", false},
		{viewer, "other", "x", false},
		{viewer, "acme", "web/../secret", false},
		{viewer, "", "", false},
		{creator, "acme", "secret", true},
	} {
		rr := httptest.NewRecorder()
		ctx := auth.WithClaimsForTest(context.Background(), c.who)
		if got := h.requireRepoProbe(ctx, rr, c.owner, c.repo); got != c.want || (!got && rr.Code != http.StatusForbidden) {
			t.Errorf("%s probes %s/%s: %v (%d), want %v", c.who.UserID, c.owner, c.repo, got, rr.Code, c.want)
		}
	}
}
