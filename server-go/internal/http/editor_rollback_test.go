package http

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

// TestEditorRollsProductionBackToItsOwnImage: docs/ROLES.md lets an editor
// put production back on an image it ran before. A tag of another repository
// is a change of what production runs and needs a project admin, even one
// production ran before.
func TestEditorRollsProductionBackToItsOwnImage(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
		t.Fatal(err)
	}
	do := func(who, method, path, body string) (int, string) {
		w := call(g.r, g.session(t, who, nil), method, "/api/projects/alpha/"+path, body)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, b := do("padmin", "PATCH", "services/web", `{"runtime":"image","image":{"repository":"docker.io/acme/web","tag":"v0"}}`); code >= 300 {
		t.Fatalf("make web an image service: %d %s", code, b)
	}
	setImage := func(repo, tag string) string {
		t.Helper()
		if code, b := do("padmin", "PATCH", "services/web", `{"image":{"repository":"`+repo+`","tag":"`+tag+`"}}`); code >= 300 {
			t.Fatalf("set image %s: %d %s", tag, code, b)
		}
		var id string
		if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" WHERE project = 'alpha' ORDER BY "createdAt" DESC LIMIT 1`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	other := setImage("docker.io/other/app", "v1")
	own := setImage("docker.io/acme/web", "v2")
	setImage("docker.io/acme/web", "v3")

	if code, b := do("editor", "POST", "revisions/"+own+"/revert?env=production", "{}"); code != http.StatusOK {
		t.Errorf("editor rollback to a tag production ran before: %d %s", code, b)
	}
	if e := g.env(t, "alpha-web-production"); e.Spec.Image == nil || e.Spec.Image.TagRef() != "docker.io/acme/web:v2" {
		t.Errorf("production after the rollback runs %+v, want docker.io/acme/web:v2", e.Spec.Image)
	}
	if code, b := do("editor", "POST", "revisions/"+other+"/revert?env=production", "{}"); code != http.StatusForbidden {
		t.Errorf("editor rollback to another repository production ran before: %d %s", code, b)
	}
	if e := g.env(t, "alpha-web-production"); e.Spec.Image == nil || e.Spec.Image.TagRef() != "docker.io/acme/web:v2" {
		t.Errorf("production after the refused rollback runs %+v, want docker.io/acme/web:v2", e.Spec.Image)
	}
}

// markLive records ref as fully rolled out in env, as the imagerelease
// watcher does.
func markLive(t *testing.T, g *envScopeRig, env string, refs ...string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"since": "2020-01-01T00:00:00Z", "refs": refs})
	if err != nil {
		t.Fatal(err)
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{imagerelease.AnnLiveImages: string(b)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.dyn.Resource(kube.GVREnvironments).Namespace("kuso").Patch(t.Context(), env, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

// TestEditorRollsProductionBackAfterAnImageDeploy is F-RB's production half:
// the admin deploys a new tag with "Deploy image", and the editor's "Roll back
// to this image" picks the tag production served before. That deploy records
// no service change, so what production served is the evidence.
func TestEditorRollsProductionBackAfterAnImageDeploy(t *testing.T) {
	t.Parallel()
	for name, live := range map[string]bool{"served": true, "never served": false} {
		t.Run(name, func(t *testing.T) {
			g, d := personRig(t)
			if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
				t.Fatal(err)
			}
			do := func(who, method, path, body string) (int, string) {
				w := call(g.r, g.session(t, who, nil), method, "/api/projects/alpha/"+path, body)
				return w.Code, strings.TrimSpace(w.Body.String())
			}
			if code, b := do("padmin", "PATCH", "services/web", `{"runtime":"image","image":{"repository":"r/alpha/web","tag":"v0"}}`); code >= 300 {
				t.Fatalf("make web an image service: %d %s", code, b)
			}
			deploy := func(tag string) string {
				t.Helper()
				if code, b := do("padmin", "PUT", "services/web/envs/production/image", `{"tag":"`+tag+`"}`); code >= 300 {
					t.Fatalf("deploy %s: %d %s", tag, code, b)
				}
				var id string
				if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" WHERE project = 'alpha' AND kind = 'environment' ORDER BY "createdAt" DESC LIMIT 1`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			v1 := deploy("v1")
			if live {
				markLive(t, g, "alpha-web-production", "r/alpha/web:v1")
			}
			deploy("v2")

			code, b := do("editor", "POST", "revisions/"+v1+"/revert?env=production", "{}")
			want, wantRef := http.StatusOK, "r/alpha/web:v1"
			if !live {
				want, wantRef = http.StatusForbidden, "r/alpha/web:v2"
			}
			if code != want {
				t.Errorf("editor rollback: %d %s, want %d", code, b, want)
			}
			if e := g.env(t, "alpha-web-production"); e.Spec.Image == nil || e.Spec.Image.TagRef() != wantRef {
				t.Errorf("production runs %+v, want %s", e.Spec.Image, wantRef)
			}
		})
	}
}

// TestEditorRevertsStagingToWhatServes is F-RB's staging half: an editor
// deploys a tag to an env group's copy, the rollout never comes up, and
// "Revert to what is serving" must take both the copy and its environment
// back to the tag still serving.
func TestEditorRevertsStagingToWhatServes(t *testing.T) {
	t.Parallel()
	for name, live := range map[string]bool{"served": true, "never served": false} {
		t.Run(name, func(t *testing.T) {
			g, _ := personRig(t)
			padmin, editor := g.session(t, "padmin", nil), g.session(t, "editor", nil)
			if w := call(g.r, padmin, "PATCH", "/api/projects/alpha/services/web-staging", `{"runtime":"image","image":{"repository":"r/alpha/web-staging","tag":"v1"}}`); w.Code >= 300 {
				t.Fatalf("make web-staging an image service: %d %s", w.Code, w.Body)
			}
			const name = "alpha-web-staging-production"
			if live {
				markLive(t, g, name, "r/alpha/web-staging:v1")
			}
			raw, err := json.Marshal(g.env(t, name).Spec)
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			ann := map[string]string{kube.AnnRolloutConfig: base64.StdEncoding.EncodeToString(raw), "deployment.kubernetes.io/revision": "1"}
			if _, err := g.cs.AppsV1().ReplicaSets("kuso").Create(t.Context(), &appsv1.ReplicaSet{
				ObjectMeta: metav1.ObjectMeta{Name: name + "-1", Namespace: "kuso", Annotations: ann, CreationTimestamp: metav1.Now(),
					Labels:          map[string]string{"app.kubernetes.io/instance": name},
					OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: name, UID: "d", Controller: &yes}}},
				Status: appsv1.ReplicaSetStatus{ReadyReplicas: 1},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.cs.AppsV1().Deployments("kuso").Create(t.Context(), &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso", UID: "d", Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}}}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			if w := call(g.r, editor, "PUT", "/api/projects/alpha/services/web-staging/envs/staging/image", `{"tag":"v2"}`); w.Code >= 300 {
				t.Fatalf("editor deploys a tag to staging: %d %s", w.Code, w.Body)
			}

			path := "/api/projects/alpha/services/web-staging/envs/staging/serving-revert"
			w := call(g.r, editor, "GET", path, "")
			var plan struct {
				Available bool
				Token     string
			}
			if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || !plan.Available {
				t.Fatalf("plan: %d %s", w.Code, w.Body)
			}
			w = call(g.r, editor, "POST", path, `{"token":"`+plan.Token+`"}`)
			want, wantRef := http.StatusOK, "r/alpha/web-staging:v1"
			if !live {
				want, wantRef = http.StatusForbidden, "r/alpha/web-staging:v2"
			}
			if w.Code != want {
				t.Errorf("editor revert: %d %s, want %d", w.Code, w.Body, want)
			}
			if e := g.env(t, name); e.Spec.Image == nil || e.Spec.Image.TagRef() != wantRef {
				t.Errorf("staging runs %+v, want %s", e.Spec.Image, wantRef)
			}
		})
	}
}
