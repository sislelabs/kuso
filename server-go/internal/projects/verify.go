package projects

import (
	"fmt"
	"strings"
	"time"

	"kuso/server/internal/kube"
)

// UpdateVerifySpec patches a service's deploy check settings. Omitted
// fields are left alone; Checks replaces the whole list.
type UpdateVerifySpec struct {
	Window *string        `json:"window,omitempty"`
	Guard  *bool          `json:"guard,omitempty"`
	Checks *[]VerifyCheck `json:"checks,omitempty"`
}

// VerifyCheck is one check as a client sends it.
type VerifyCheck struct {
	Path           string `json:"path"`
	Status         int    `json:"status,omitempty"`
	Contains       string `json:"contains,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

func verifyCheckRequests(in []kube.KusoVerifyCheck) []VerifyCheck {
	out := make([]VerifyCheck, 0, len(in))
	for _, c := range in {
		out = append(out, VerifyCheck(c))
	}
	return out
}

const maxVerifyChecks = 10

// CheckVerify reports what a save of req would be refused for.
func CheckVerify(req *UpdateVerifySpec) error {
	if req == nil {
		return nil
	}
	_, err := applyVerify(nil, req)
	return err
}

// applyVerify returns cur with req applied, nil when nothing is left set.
func applyVerify(cur *kube.KusoServiceVerify, req *UpdateVerifySpec) (*kube.KusoServiceVerify, error) {
	out := kube.KusoServiceVerify{}
	if cur != nil {
		out = *cur
	}
	if req.Window != nil {
		w := strings.TrimSpace(*req.Window)
		if w != "" {
			d, err := time.ParseDuration(w)
			if err != nil || d < kube.VerifyWindowMin || d > kube.VerifyWindowMax {
				return nil, fmt.Errorf("%w: verify.window must be a duration from %s to %s, like 2m", ErrInvalid, kube.VerifyWindowMin, kube.VerifyWindowMax)
			}
		}
		out.Window = w
	}
	if req.Guard != nil {
		out.Guard = *req.Guard
	}
	if req.Checks != nil {
		checks, err := normalizeVerifyChecks(*req.Checks)
		if err != nil {
			return nil, err
		}
		out.Checks = checks
	}
	if out.Window == "" && !out.Guard && len(out.Checks) == 0 {
		return nil, nil
	}
	return &out, nil
}

func normalizeVerifyChecks(in []VerifyCheck) ([]kube.KusoVerifyCheck, error) {
	if len(in) > maxVerifyChecks {
		return nil, fmt.Errorf("%w: verify.checks holds at most %d checks", ErrInvalid, maxVerifyChecks)
	}
	out := make([]kube.KusoVerifyCheck, 0, len(in))
	seen := map[string]bool{}
	for _, c := range in {
		c.Path = strings.TrimSpace(c.Path)
		if c.Path == "" || len(c.Path) > 512 || !strings.HasPrefix(c.Path, "/") || strings.HasPrefix(c.Path, "//") || strings.ContainsAny(c.Path, " \t\r\n\\") {
			return nil, fmt.Errorf("%w: verify check path %q must be an absolute path like /health", ErrInvalid, c.Path)
		}
		if seen[c.Path] {
			return nil, fmt.Errorf("%w: verify check %s is listed twice", ErrInvalid, c.Path)
		}
		seen[c.Path] = true
		if c.Status != 0 && (c.Status < 100 || c.Status > 599) {
			return nil, fmt.Errorf("%w: verify check %s: status must be an HTTP status from 100 to 599", ErrInvalid, c.Path)
		}
		if len(c.Contains) > 256 {
			return nil, fmt.Errorf("%w: verify check %s: contains is longer than 256 characters", ErrInvalid, c.Path)
		}
		if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 30 {
			return nil, fmt.Errorf("%w: verify check %s: timeoutSeconds must be from 1 to 30", ErrInvalid, c.Path)
		}
		out = append(out, kube.KusoVerifyCheck(c))
	}
	return out, nil
}
