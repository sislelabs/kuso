package handlers

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// D-3: a mysql restore signs in as the admin, or the app user stops at the
// first view, routine, trigger or event root defined.
func TestMySQLAdminEnv(t *testing.T) {
	t.Parallel()
	show := func(cr *kube.KusoAddon) map[string]string {
		out := map[string]string{}
		for _, e := range mysqlAdminEnv(cr) {
			v := e.Value
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
				v = e.ValueFrom.SecretKeyRef.Name + "/" + e.ValueFrom.SecretKeyRef.Key
			}
			out[e.Name] = v
		}
		return out
	}
	addon := func(spec kube.KusoAddonSpec) *kube.KusoAddon {
		return &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-my"}, Spec: spec}
	}
	for _, tc := range []struct {
		name       string
		cr         *kube.KusoAddon
		user, pass string
	}{
		{"appRole", addon(kube.KusoAddonSpec{Kind: "mysql", AppRole: true}), "p-my-admin/ADMIN_USER", "p-my-admin/ADMIN_PASSWORD"},
		{"legacy root shares the app password", addon(kube.KusoAddonSpec{Kind: "mysql"}), "root", "p-my-conn/MYSQL_PASSWORD"},
		{"external", addon(kube.KusoAddonSpec{Kind: "mysql", External: &kube.KusoAddonExternal{SecretName: "x"}}), "", ""},
		{"postgres", addon(kube.KusoAddonSpec{Kind: "postgres", AppRole: true}), "", ""},
	} {
		got := show(tc.cr)
		if got["MYSQL_ADMIN_USER"] != tc.user || got["MYSQL_ADMIN_PASSWORD"] != tc.pass {
			t.Errorf("%s: %v, want user %q password %q", tc.name, got, tc.user, tc.pass)
		}
	}
}

// data-3: only an appRole addon has a superuser apart from its conn role.
func TestPostgresAdminEnv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec kube.KusoAddonSpec
		want string
	}{
		{"appRole", kube.KusoAddonSpec{Kind: "postgres", AppRole: true}, "p-pg-admin"},
		{"legacy", kube.KusoAddonSpec{Kind: "postgres"}, ""},
		{"external", kube.KusoAddonSpec{Kind: "postgres", AppRole: true, External: &kube.KusoAddonExternal{SecretName: "x"}}, ""},
		{"mysql", kube.KusoAddonSpec{Kind: "mysql", AppRole: true}, ""},
	} {
		got := ""
		for _, e := range postgresAdminEnv(&kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-pg"}, Spec: tc.spec}) {
			got = e.ValueFrom.SecretKeyRef.Name
			if !*e.ValueFrom.SecretKeyRef.Optional {
				t.Errorf("%s: %s must be optional", tc.name, e.Name)
			}
		}
		if got != tc.want {
			t.Errorf("%s: secret %q, want %q", tc.name, got, tc.want)
		}
	}
}
