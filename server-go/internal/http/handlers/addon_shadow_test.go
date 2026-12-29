package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
)

// r9:SL-10: a service value named like a key an addon provides replaces the
// addon's in the pods, so it needs --force; a name of its own doesn't.
func TestSetEnvVarRefusesToShadowAnAddonKey(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	if _, err := f.k.Clientset.CoreV1().Secrets("kuso").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-db-conn", Namespace: "kuso"},
		Data:       map[string][]byte{"DATABASE_URL": []byte("postgres://db")},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	put := func(name, body string) *httptest.ResponseRecorder {
		c := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
		req := httptest.NewRequest("PUT", "/api/projects/p1/services/web/env-vars/"+name, strings.NewReader(body))
		w := httptest.NewRecorder()
		f.r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c)))
		return w
	}
	w := put("DATABASE_URL", `{"value":"postgres://typo","auto":true}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "from addon db") || !strings.Contains(w.Body.String(), `"shadowed"`) {
		t.Errorf("shadowing DATABASE_URL: %d %s", w.Code, w.Body)
	}
	if w := put("DATABASE_URL", `{"value":"${{ cache.DATABASE_URL }}","auto":true}`); w.Code != 409 {
		t.Errorf("reference to another addon's key: %d %s", w.Code, w.Body)
	}
	if w := put("DATABASE_URL", `{"value":"${{ db.POOLER_URL }}","auto":true}`); w.Code != 409 {
		t.Errorf("reference to another key of the addon: %d %s", w.Code, w.Body)
	}
	if w := put("DATABASE_URL", `{"value":"${{ db.DATABASE_URL }}","auto":true}`); strings.Contains(w.Body.String(), "shadowed") {
		t.Errorf("reference to the key itself: %d %s", w.Code, w.Body)
	}
	if w := put("DATABASE_URL", `{"value":"postgres://other","auto":true,"force":true}`); w.Code >= 300 {
		t.Errorf("forced: %d %s", w.Code, w.Body)
	}
	if w := put("LOG_LEVEL", `{"value":"debug","auto":true}`); w.Code >= 300 {
		t.Errorf("own name: %d %s", w.Code, w.Body)
	}
}
