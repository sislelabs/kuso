package handlers

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/secrets"
)

// The server makes the value, stores it, and answers without it; an
// env-limited token may generate in its env only.
func TestGenerateSecret(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	stored := func() string {
		t.Helper()
		sec, err := f.k.Clientset.CoreV1().Secrets("kuso").Get(context.Background(), secrets.Name("p1", "web", "qa"), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return string(sec.Data["JWT_SECRET"])
	}
	w := f.do([]string{"qa"}, "POST", "/services/web/secrets/generate", `{"key":"JWT_SECRET","env":"qa","format":"alnum","length":40}`)
	if w.Code != 200 {
		t.Fatalf("generate: %d %s", w.Code, w.Body)
	}
	value := stored()
	if !regexp.MustCompile(`^[A-Za-z0-9]{40}$`).MatchString(value) {
		t.Fatalf("stored value %q is not 40 alphanumerics", value)
	}
	if strings.Contains(w.Body.String(), value) {
		t.Fatalf("the answer carries the value: %s", w.Body)
	}
	var out generateSecretResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !out.Generated || out.Fingerprint != secrets.Fingerprint(value) {
		t.Fatalf("answer = %+v (%v)", out, err)
	}

	w = f.do([]string{"qa"}, "POST", "/services/web/secrets/generate", `{"key":"JWT_SECRET","env":"qa","ifMissing":true}`)
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Generated || stored() != value {
		t.Fatalf("if-missing on an existing key: %d %s", w.Code, w.Body)
	}
	if w = f.do([]string{"qa"}, "POST", "/services/web/secrets/generate", `{"key":"JWT_SECRET","env":"qa"}`); w.Code != 200 || stored() == value {
		t.Fatalf("a plain generate rotates: %d %s", w.Code, w.Body)
	}
	for body, want := range map[string]int{
		`{"key":"JWT_SECRET","env":"production"}`:          403,
		`{"key":"JWT_SECRET"}`:                             403,
		`{"key":"JWT_SECRET","env":"qa","format":"emoji"}`: 400,
		`{"key":"JWT_SECRET","env":"qa","length":8}`:       400,
		`{"env":"qa"}`:                    400,
		`{"key":"a/b.sql.gz","env":"qa"}`: 400,
	} {
		if w := f.do([]string{"qa"}, "POST", "/services/web/secrets/generate", body); w.Code != want {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, want)
		}
	}
}

func TestGenerateFormats(t *testing.T) {
	t.Parallel()
	for format, re := range map[string]string{
		"hex":    `^[0-9a-f]{33}$`,
		"base64": `^[A-Za-z0-9_-]{33}$`,
		"alnum":  `^[A-Za-z0-9]{33}$`,
		"uuid":   `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
	} {
		a, err := secrets.Generate(format, 33)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := secrets.Generate(format, 33)
		if !regexp.MustCompile(re).MatchString(a) || a == b {
			t.Errorf("%s: %q, %q", format, a, b)
		}
	}
}
