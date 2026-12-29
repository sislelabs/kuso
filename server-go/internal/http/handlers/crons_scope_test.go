package handlers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// A read token may list crons, but sees no command, URL, image or variable.
func TestScopedCronsHideWhatTheyRun(t *testing.T) {
	t.Parallel()
	in := []kube.KusoCron{{
		ObjectMeta: metav1.ObjectMeta{Name: "p-web-nightly", Annotations: map[string]string{"x": "secretish"}},
		Spec: kube.KusoCronSpec{Project: "p", Service: "p-web", Schedule: "@daily", Command: []string{"secretish"}, URL: "https://secretish",
			Image: &kube.KusoImage{Repository: "secretish"}, EnvFromSecrets: []string{"secretish"}, Env: []kube.KusoRunEnv{{Name: "secretish"}},
			OnFailure: &kube.KusoCronOnFailure{WebhookURL: "https://secretish"}},
	}}
	list := func(a auth.Access) string {
		ctx := auth.WithClaimsForTest(context.Background(), &auth.Claims{Scope: &auth.TokenScope{Access: a}})
		b, _ := json.Marshal(scopedCrons(ctx, in))
		return string(b)
	}
	for _, a := range []auth.Access{auth.AccessRead, auth.AccessDeploy} {
		if got := list(a); strings.Contains(got, "secretish") || !strings.Contains(got, "@daily") {
			t.Errorf("%s: %s", a, got)
		}
	}
	if got := list(auth.AccessFull); !strings.Contains(got, "secretish") {
		t.Errorf("full: %s", got)
	}
}
