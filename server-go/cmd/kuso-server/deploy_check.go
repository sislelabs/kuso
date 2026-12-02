package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/reqlog"
)

// deployCheckActions is verdict.Actions over the projects and builds
// services, keeping verdict free of both.
type deployCheckActions struct {
	proj   *projects.Service
	builds *builds.Service
}

func (a deployCheckActions) Revert(ctx context.Context, v db.DeployVerdict) (string, error) {
	plan, err := a.proj.GuardRevert(ctx, v.Project, v.Namespace, v.EnvName, v.Image)
	if err != nil {
		return "", err
	}
	var fields []string
	seen := map[string]bool{}
	for _, c := range plan.Changes {
		if !seen[c.Field] {
			seen[c.Field] = true
			fields = append(fields, c.Field)
		}
	}
	return strings.Join(fields, ", "), nil
}

func (a deployCheckActions) MarkCheckFailed(ctx context.Context, namespace, build, msg string) error {
	return a.builds.MarkCheckFailed(ctx, namespace, build, msg)
}

// requestLogOn reports whether Traefik's access log reaches the request
// log, re-detected every ten minutes.
func requestLogOn(kc *kube.Client) func(context.Context) bool {
	cfg := reqlog.LoadConfig()
	var mu sync.Mutex
	var at time.Time
	var on bool
	return func(ctx context.Context) bool {
		if !cfg.Enabled {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < 10*time.Minute {
			return on
		}
		st, err := reqlog.Detect(ctx, kc)
		if err != nil {
			return on
		}
		at, on = time.Now(), st.Found && st.Enabled
		return on
	}
}
