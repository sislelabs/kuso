package handlers

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/spec"
)

func TestApplyStartsFirstBuilds(t *testing.T) {
	t.Parallel()
	repo := &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
	})
	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	if _, err := k.CreateKusoProject(t.Context(), "kuso", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "p1"}}); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]kube.KusoServiceSpec{
		"web":    {Project: "p1", Runtime: "dockerfile", Repo: repo},
		"broken": {Project: "p1", Runtime: "dockerfile", Repo: repo},
		"redis":  {Project: "p1", Runtime: "image"},
	} {
		if _, err := k.CreateKusoService(t.Context(), "kuso", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: "p1-" + name, Labels: map[string]string{kube.LabelProject: "p1", kube.LabelService: name}}, Spec: s,
		}); err != nil {
			t.Fatal(err)
		}
	}
	fb := &fakeFirstBuild{}
	h := &ProjectsHandler{Svc: projects.New(k, "kuso"), FirstBuildTrigger: fb}
	got := h.applyFirstBuilds(t.Context(), "p1", &spec.ApplyResult{
		Plan:   &spec.Plan{ServicesToCreate: []string{"web", "broken", "redis", "refused"}},
		Errors: []spec.StepError{{Resource: "service:broken", Op: "env", Message: "x"}},
	})
	var names []string
	for n := range got {
		names = append(names, n)
	}
	slices.Sort(names)
	if fb.calls != 1 || !slices.Equal(names, []string{"broken", "web"}) || !got["web"].Triggered || got["broken"].Triggered || got["broken"].Error == "" {
		t.Errorf("%d builds, %+v %+v", fb.calls, got["web"], got["broken"])
	}
}
