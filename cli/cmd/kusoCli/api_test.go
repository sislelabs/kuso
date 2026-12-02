package kusoCli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// --jq on an error answer printed a jq type error and hid the 404.
func TestAPIJQLeavesAnErrorBodyAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"service shop/nope not found","code":"not_found"}`))
	}))
	defer srv.Close()
	prev := api
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api, apiJQ = prev, "" })
	out, err := runRoot(t, "api", "GET", "projects/shop/services/nope", "--jq", ".[].name")
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(out, "not found") {
		t.Errorf("out %q err %v", out, err)
	}
}

func TestAPISpecFlag(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path
		_, _ = w.Write([]byte(`{"openapi":"3.0.3"}`))
	}))
	defer srv.Close()
	prev := api
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api, apiSpec = prev, false })
	out, err := runRoot(t, "api", "--spec")
	if err != nil || got != "GET /api/openapi.json" || !strings.Contains(out, `"openapi": "3.0.3"`) {
		t.Errorf("%q %q %v", got, out, err)
	}
	if _, err := runRoot(t, "api", "--spec", "projects"); err == nil {
		t.Error("--spec takes no path")
	}
}

func TestRenderAPIResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		include bool
		status  int
		header  http.Header
		// exact, when set, is the whole expected output; otherwise every
		// contains substring must appear.
		exact    string
		contains []string
	}{
		// Pretty-printed, indented output.
		{name: "PrettyJSON", body: `{"b":2,"a":1}`, status: 200, contains: []string{"\n  "}},
		{name: "RawNonJSON", body: "plain text", status: 200, exact: "plain text\n"},
		{name: "Include", body: `{}`, include: true, status: 201,
			header:   http.Header{"Content-Type": []string{"application/json"}},
			contains: []string{"HTTP 201", "Content-Type: application/json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := renderAPIResponse(&buf, []byte(tc.body), tc.include, tc.status, tc.header); err != nil {
				t.Fatal(err)
			}
			if tc.exact != "" && buf.String() != tc.exact {
				t.Fatalf("output = %q, want %q", buf.String(), tc.exact)
			}
			for _, w := range tc.contains {
				if !strings.Contains(buf.String(), w) {
					t.Fatalf("output missing %q:\n%s", w, buf.String())
				}
			}
		})
	}
}
