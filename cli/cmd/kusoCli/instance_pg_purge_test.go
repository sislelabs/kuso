package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestInstancePGDisable_PurgeConfirms(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			query = r.URL.RawQuery
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api, instancePGDisablePurge, instancePGDisableYes = nil, false, false })
	if _, err := runRoot(t, "instance-pg", "disable", "--purge-data", "--yes"); err != nil {
		t.Fatal(err)
	}
	if query != "purgeData=true&confirm=instance-pg" {
		t.Errorf("sent ?%s", query)
	}
}
