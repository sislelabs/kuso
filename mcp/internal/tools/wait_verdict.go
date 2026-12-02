package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

// deployCheck is one row of GET .../deploy-checks.
type deployCheck struct {
	Environment   string `json:"environment"`
	Build         string `json:"build"`
	PreviousBuild string `json:"previousBuild"`
	Image         string `json:"image"`
	PreviousImage string `json:"previousImage"`
	ServingSince  string `json:"servingSince"`
	WindowEndsAt  string `json:"windowEndsAt"`
	State         string `json:"state"`
	Summary       string `json:"summary"`
	Guard         string `json:"guard"`
	GuardDetail   string `json:"guardDetail"`
	Evidence      []struct {
		Kind      string `json:"kind"`
		Regressed bool   `json:"regressed"`
		Summary   string `json:"summary"`
	} `json:"evidence"`
}

type verifyCheck struct {
	Path     string `json:"path"`
	Status   int    `json:"status,omitempty"`
	Contains string `json:"contains,omitempty"`
}

// parseChecks reads PATH[=STATUS][#TEXT] checks, the form the CLI's
// --verify-check takes.
func parseChecks(in []string) ([]verifyCheck, error) {
	out := make([]verifyCheck, 0, len(in))
	for _, s := range in {
		rest, text, _ := strings.Cut(strings.TrimSpace(s), "#")
		path, status, hasStatus := strings.Cut(rest, "=")
		c := verifyCheck{Path: strings.TrimSpace(path), Contains: text}
		if !strings.HasPrefix(c.Path, "/") {
			return nil, fmt.Errorf("check %q: start with the path, like /checkout=200#Add to cart", s)
		}
		if hasStatus {
			n, err := strconv.Atoi(strings.TrimSpace(status))
			if err != nil || n < 100 || n > 599 {
				return nil, fmt.Errorf("check %q: %q is not an HTTP status", s, status)
			}
			c.Status = n
		}
		out = append(out, c)
	}
	return out, nil
}

// checkStartGrace is how long after a rollout finished the server may
// take to start checking it (its watcher ticks every 15s).
const checkStartGrace = 45 * time.Second

// verdictStep reads the deploy check of each env's current version. done
// with text "" means no env has one to wait for.
func (w *waiter) verdictStep(ctx context.Context, envs []string) (text string, done bool, err error) {
	var lines []string
	pending := false
	for _, env := range envs {
		since, err := time.Parse(time.RFC3339, w.servingSince[env])
		if err != nil {
			continue
		}
		var rows []deployCheck
		path := apiPath("api", "projects", w.args.Project, "services", w.args.Service, "deploy-checks") + "?limit=5&env=" + env
		if err := w.client.GetJSON(ctx, path, &rows); err != nil {
			var ae *kusoclient.APIError
			if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
				return "", true, nil // a server without deploy checks
			}
			return "", false, err
		}
		row, found := matchCheck(rows, since)
		switch {
		case !found && time.Since(since) < checkStartGrace:
			pending = true
			w.last = env + " serves the change; the deploy check is about to start"
		case !found:
		case row.State == "watching":
			pending = true
			w.last = fmt.Sprintf("%s serves the change; the deploy check watches it until %s", env, clockOf(row.WindowEndsAt))
		default:
			lines = append(lines, w.verdictLine(env, row))
		}
	}
	if pending {
		return "", false, nil
	}
	return strings.Join(lines, "\n"), true, nil
}

func matchCheck(rows []deployCheck, since time.Time) (deployCheck, bool) {
	for _, r := range rows {
		t, err := time.Parse(time.RFC3339, r.ServingSince)
		if err == nil && t.Sub(since) > -2*time.Second && t.Sub(since) < 2*time.Second {
			return r, true
		}
	}
	return deployCheck{}, false
}

func clockOf(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.UTC().Format("15:04:05 UTC")
}

func (w *waiter) verdictLine(env string, r deployCheck) string {
	where := fmt.Sprintf("%s/%s (%s)", w.args.Project, w.args.Service, env)
	switch r.State {
	case "healthy":
		return "HEALTHY: " + where + ": " + r.Summary
	case "inconclusive":
		return "SERVING, NOT VERIFIED: " + where + ": " + r.Summary
	}
	out := "REGRESSED: " + where + " serves the new version but the deploy check found: " + r.Summary
	for _, e := range r.Evidence {
		if e.Regressed {
			out += "\n  - " + wrapUntrusted(clip(e.Summary, 400))
		}
	}
	switch r.Guard {
	case "reverted":
		out += "\nThe guard " + r.GuardDetail + "."
	case "held", "revert_failed":
		out += "\nNot reverted: " + r.GuardDetail + "."
	default:
		if r.Image != r.PreviousImage {
			out += fmt.Sprintf("\nGo back: rollback project=%s service=%s env=%s build=%s confirm=true. diagnose shows what changed.", w.args.Project, w.args.Service, env, fallback(r.PreviousBuild, "<the build before, from list_builds>"))
		} else {
			out += fmt.Sprintf("\nGo back: undo project=%s service=%s (the image didn't change; the config did). diagnose shows what changed.", w.args.Project, w.args.Service)
		}
	}
	return out
}
