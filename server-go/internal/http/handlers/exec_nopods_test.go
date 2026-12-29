package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"k8s.io/client-go/tools/remotecommand"

	"kuso/server/internal/kube"
)

// An exec that finds no pod says why: no such service, asleep, or no ready pod.
func TestExecNoPodsReason(t *testing.T) {
	t.Parallel()
	h, _, _ := execHandler(t, func(context.Context, remotecommand.StreamOptions) error { return nil })
	ctx := context.Background()
	asleep := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{AutoSleep: true}}
	for _, c := range []struct {
		name, service string
		env           *kube.KusoEnvironment
		code          int
		want          string
	}{
		{"missing service", "nope", nil, http.StatusNotFound, `has no service "nope"`},
		{"asleep", "web", asleep, http.StatusServiceUnavailable, "kuso project service wake p1 web --env production"},
		{"no ready pod", "web", nil, http.StatusServiceUnavailable, "no running pods for web in production"},
	} {
		code, msg := h.noPodsReason(ctx, "p1", c.service, "", c.env)
		if code != c.code || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %d %q, want %d %q", c.name, code, msg, c.code, c.want)
		}
	}
}
