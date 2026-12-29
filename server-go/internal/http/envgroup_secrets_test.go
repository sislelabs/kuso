package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// An editor's env group gets production's secret keys without their values,
// and says which ones need one; a project admin's keeps the values.
func TestEnvGroupCopiesProductionSecretsOnlyForAdmins(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		who, group, want string
	}{{"editor", "stg2", ""}, {"padmin", "stg3", "service-secret"}} {
		t.Run(c.who, func(t *testing.T) {
			g, _ := personRig(t)
			w := call(g.r, g.session(t, c.who, nil), "POST", "/api/projects/alpha/env-groups", `{"name":"`+c.group+`"}`)
			if w.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", w.Code, w.Body)
			}
			sec, err := g.cs.CoreV1().Secrets("kuso").Get(t.Context(), "alpha-web-"+c.group+"-secrets", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if v, ok := sec.Data["SERVICE_KEY"]; !ok || string(v) != c.want {
				t.Errorf("SERVICE_KEY = %q (present %t), want %q", v, ok, c.want)
			}
			var sum struct{ Warnings []string }
			if err := json.Unmarshal(w.Body.Bytes(), &sum); err != nil {
				t.Fatal(err)
			}
			emptied := slices.ContainsFunc(sum.Warnings, func(s string) bool {
				return strings.HasPrefix(s, "web-"+c.group+": 1 secret(s) left empty (SERVICE_KEY)")
			})
			if emptied != (c.want == "") {
				t.Errorf("left-empty warning = %t: %q", emptied, sum.Warnings)
			}
		})
	}
}
