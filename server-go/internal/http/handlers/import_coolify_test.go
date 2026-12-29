package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sislelabs/kuso/coolify"
)

func TestImportCoolify_SnapshotFailureStatus(t *testing.T) {
	t.Parallel()
	h := &ImportCoolifyHandler{Logger: quietLogger()}
	for _, tc := range []struct {
		err  error
		code int
		msg  string
	}{
		{fmt.Errorf("list projects: %w: body-of-upstream", coolify.ErrTokenRefused), 422, "refused the token"},
		{fmt.Errorf("list projects: %w", context.DeadlineExceeded), 504, "timed out"},
		{errors.New("list projects: 500 body-of-upstream"), 502, "couldn't reach Coolify"},
	} {
		rr := httptest.NewRecorder()
		h.snapshotFailed(rr, "test", tc.err)
		if body := rr.Body.String(); rr.Code != tc.code || !strings.Contains(body, tc.msg) || strings.Contains(body, "body-of-upstream") {
			t.Errorf("%v: %d %s, want %d with %q", tc.err, rr.Code, body, tc.code, tc.msg)
		}
	}
}
