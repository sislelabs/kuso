package coolify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSnapshot_TellsARefusedTokenFromAnOutage(t *testing.T) {
	for status, refused := range map[int]bool{401: true, 403: true, 500: false, 502: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		_, err := Snapshot(context.Background(), New(srv.URL, "t"))
		srv.Close()
		if err == nil || errors.Is(err, ErrTokenRefused) != refused {
			t.Errorf("Coolify answers %d: err = %v, want ErrTokenRefused = %v", status, err, refused)
		}
	}
}
