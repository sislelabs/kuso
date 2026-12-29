package marketplace

import (
	"errors"
	"strings"
	"testing"
)

const tmplWithPrompt = `apiVersion: kuso/v1
project: PLACEHOLDER
services:
  - name: app
    runtime: image
    port: 3000
    image: { repository: ghcr.io/x/app, tag: "1.0" }
    domains:
      - { host: "${{ prompt.host }}", tls: true }
    env:
      ADMIN_EMAIL: "${{ prompt.admin_email }}"
      SECRET: { generate: hex32 }
`

func mustManifest(t *testing.T, prompts ...Prompt) *Manifest {
	t.Helper()
	return &Manifest{Name: "app", Title: "App", Description: "d", Category: "data", Prompts: prompts}
}

func TestRenderTemplate_RejectsWithErrRender(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		prompts []Prompt
		tmpl    string
		answers map[string]string
	}{
		{
			name: "MissingRequired",
			prompts: []Prompt{{Key: "host", Title: "Host", Kind: "domain", Required: true},
				{Key: "admin_email", Title: "E", Kind: "string", Required: true}},
			tmpl:    tmplWithPrompt,
			answers: map[string]string{"host": "app.example.com"},
		},
		{
			// Template references a token with no matching prompt.
			name:    "UnknownToken",
			prompts: []Prompt{{Key: "host", Title: "H", Kind: "domain", Required: true}},
			tmpl:    strings.Replace(tmplWithPrompt, "${{ prompt.admin_email }}", "${{ prompt.nope }}", 1),
			answers: map[string]string{"host": "h.example.com"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := mustManifest(t, tc.prompts...)
			_, _, err := RenderTemplate(m, []byte(tc.tmpl), "shop", tc.answers)
			if !errors.Is(err, ErrRender) {
				t.Fatalf("want ErrRender, got %v", err)
			}
		})
	}
}

func TestRenderTemplate_NoInjection(t *testing.T) {
	t.Parallel()
	// An answer containing YAML/structure must land as a plain string,
	// never alter the parsed structure (we substitute post-parse).
	m := mustManifest(t, Prompt{Key: "host", Title: "H", Kind: "domain", Required: true},
		Prompt{Key: "admin_email", Title: "E", Kind: "string", Required: true})
	f, _, err := RenderTemplate(m, []byte(tmplWithPrompt), "shop", map[string]string{
		"host":        "h.example.com",
		"admin_email": "x\"\n    EVIL: injected",
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if _, ok := f.Services[0].Env["EVIL"]; ok {
		t.Fatalf("injection succeeded — structure was altered")
	}
	if !strings.Contains(f.Services[0].Env["ADMIN_EMAIL"].Value, "EVIL: injected") {
		t.Fatalf("answer not stored verbatim: %q", f.Services[0].Env["ADMIN_EMAIL"].Value)
	}
}

// A size declared on the service in the template wins over the manifest's.
func TestRenderTemplate_TemplateSizeWins(t *testing.T) {
	t.Parallel()
	m := mustManifest(t)
	m.Size = "large"
	tmpl := "apiVersion: kuso/v1\nproject: x\nservices:\n  - name: app\n    runtime: image\n    size: small\n    image: { repository: ghcr.io/x/app, tag: \"1\" }\n"
	f, _, err := RenderTemplate(m, []byte(tmpl), "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Services[0].Size; got != "small" {
		t.Fatalf("service size = %q, want small", got)
	}
}

// kuso stores no empty variables, so an optional prompt left blank leaves its
// variable out.
func TestRenderTemplate_BlankOptionalPromptLeavesVarOut(t *testing.T) {
	t.Parallel()
	m := mustManifest(t,
		Prompt{Key: "host", Title: "Host", Kind: "domain", Required: true},
		Prompt{Key: "admin_email", Title: "Email", Kind: "string"},
	)
	f, _, err := RenderTemplate(m, []byte(tmplWithPrompt), "shop", map[string]string{"host": "app.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Services[0].Env["ADMIN_EMAIL"]; ok {
		t.Errorf("ADMIN_EMAIL = %+v, want it left out", v)
	}
}

func TestRenderTemplate_StampsManifestSize(t *testing.T) {
	m := mustManifest(t,
		Prompt{Key: "host", Title: "Host", Kind: "domain", Required: true},
		Prompt{Key: "admin_email", Title: "Email", Kind: "string", Required: true},
	)
	m.Size = "large"
	f, _, err := RenderTemplate(m, []byte(tmplWithPrompt), "shop",
		map[string]string{"host": "app.example.com", "admin_email": "a@b.co"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Services[0].Size; got != "large" {
		t.Fatalf("service size = %q, want large", got)
	}
	out, _ := MarshalFile(f)
	if !strings.Contains(string(out), "size: large") {
		t.Fatalf("rendered kuso.yaml lacks size:\n%s", out)
	}
}
