package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestDomainRuleFlags(t *testing.T) {
	f := domainRuleFlags{path: "/api", stripPath: true, headers: []string{"X-Frame-Options: DENY", "Cache-Control:  no-store"}, replace: true}
	var req kusoApi.AddDomainRequest
	if err := f.apply(&req); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(req)
	want := `{"host":"","tls":false,"path":"/api","stripPath":true,"headers":{"Cache-Control":"no-store","X-Frame-Options":"DENY"},"replace":true}`
	if string(b) != want {
		t.Errorf("body = %s\nwant   %s", b, want)
	}
	if err := (&domainRuleFlags{headers: []string{"nope"}}).apply(new(kusoApi.AddDomainRequest)); err == nil {
		t.Error("a header without a colon was accepted")
	}
	if got := describeDomainRules(req.DomainRules); got != "\tpath=/api; strip-path; Cache-Control: no-store; X-Frame-Options: DENY" {
		t.Errorf("description %q", got)
	}
}

// `service set --domains` sends a plain host list; the rules of hosts that
// stay must travel with it or the PATCH would clear them.
func TestServiceSetDomainsKeepsRules(t *testing.T) {
	var patched struct {
		Domains []kusoApi.PatchServiceDomain `json:"domains"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &patched)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"spec":{"domains":[{"host":"shop.io","path":"/api","headers":{"X-A":"b"}},{"host":"old.io"}]}}`))
	}))
	defer srv.Close()
	prev := api
	defer func() { api = prev }()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "tok")

	if err := serviceSetCmd.Flags().Set("domains", "Shop.io,new.io"); err != nil {
		t.Fatal(err)
	}
	defer func() { serviceSetCmd.Flags().Lookup("domains").Changed = false; serviceSetDomains = "" }()
	if err := serviceSetCmd.RunE(serviceSetCmd, []string{"shop", "api"}); err != nil {
		t.Fatal(err)
	}
	want := []kusoApi.PatchServiceDomain{
		{Host: "Shop.io", TLS: true, DomainRules: kusoApi.DomainRules{Path: "/api", Headers: map[string]string{"X-A": "b"}}},
		{Host: "new.io", TLS: true},
	}
	if !reflect.DeepEqual(patched.Domains, want) {
		t.Errorf("patched %+v", patched.Domains)
	}
}
