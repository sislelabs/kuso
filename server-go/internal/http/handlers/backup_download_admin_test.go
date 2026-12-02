package handlers

import (
	"context"
	"net/url"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// D-2: an appRole addon's conn role cannot pg_dump a table it owns with
// FORCE ROW LEVEL SECURITY, so the direct download dumps as the admin.
func TestAddonDSN_AppRoleDumpsAsAdmin(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-db-conn", Namespace: "kuso"},
		Data: map[string][]byte{
			"POSTGRES_HOST": []byte("shop-db"), "POSTGRES_USER": []byte("kuso"),
			"POSTGRES_DB": []byte("shop"), "POSTGRES_PASSWORD": []byte("app-pw"),
		},
	}, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-db-admin", Namespace: "kuso"},
		Data:       map[string][]byte{"ADMIN_USER": []byte("postgres"), "ADMIN_PASSWORD": []byte("admin-pw")},
	})
	h := &BackupsHandler{Kube: &kube.Client{Clientset: cs}}
	for _, tc := range []struct {
		appRole      bool
		user, passwd string
	}{{true, "postgres", "admin-pw"}, {false, "kuso", "app-pw"}} {
		cr := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "shop-db"}, Spec: kube.KusoAddonSpec{Kind: "postgres", AppRole: tc.appRole}}
		dsn, err := h.addonDSN(context.Background(), "kuso", cr)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if pw, _ := u.User.Password(); u.User.Username() != tc.user || pw != tc.passwd || u.Path != "/shop" {
			t.Errorf("appRole=%t: user %q password %q path %q, want %q %q /shop", tc.appRole, u.User.Username(), pw, u.Path, tc.user, tc.passwd)
		}
	}
}
