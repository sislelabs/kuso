package kube

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

func TestLeaseClient_GivesUpOnAHungAPI(t *testing.T) {
	old := leaseCallTimeout
	leaseCallTimeout = 100 * time.Millisecond
	t.Cleanup(func() { leaseCallTimeout = old })
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	c, err := newClientFromConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		_, err := c.LeaseClient().CoordinationV1().Leases("kuso").Get(t.Context(), "l", metav1.GetOptions{})
		got <- err
	}()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("a hung API answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call is still waiting")
	}
}
