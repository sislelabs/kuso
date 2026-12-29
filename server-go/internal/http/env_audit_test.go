package http

import (
	"net/http"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// A change of an env group's copy is on record as its group's environment,
// however it was addressed.
func TestEnvVarAudit_NamesTheGroupsEnvironment(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	envs := g.dyn.Resource(kube.GVREnvironments).Namespace("kuso")
	e, err := envs.Get(t.Context(), "alpha-web-staging-production", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(e.Object, "alpha-web", "metadata", "annotations", kube.AnnEnvGroupSource); err != nil {
		t.Fatal(err)
	}
	if _, err := envs.Update(t.Context(), e, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cs.AppsV1().Deployments("kuso").Create(t.Context(), &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: e.GetName()}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Audit"`); err != nil {
		t.Fatal(err)
	}
	owner := g.session(t, "owner", nil)
	for _, c := range [][3]string{
		{http.MethodPut, "/api/projects/alpha/services/web/envs/staging/env-vars/STG", `{"value":"1"}`},
		{http.MethodDelete, "/api/projects/alpha/services/web-staging/envs/production/env-vars/STG", ""},
		{http.MethodPost, "/api/projects/alpha/services/web/restart", `{"env":"staging"}`},
	} {
		if _, w := g.do(owner, c[0], c[1], c[2]); w.Code >= 300 {
			t.Fatalf("%s %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	var staging, all int
	for deadline := time.Now().Add(5 * time.Second); all < 3 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := d.QueryRowContext(t.Context(), `SELECT count(*), count(*) FILTER (WHERE app = 'web' AND phase = 'staging')
			FROM "Audit" WHERE action IN ('service.env.set','service.env.unset','service.restart')`).Scan(&all, &staging); err != nil {
			t.Fatal(err)
		}
	}
	if all != 3 || staging != 3 {
		t.Fatalf("%d of %d rows name web's staging, want 3 of 3", staging, all)
	}
}
