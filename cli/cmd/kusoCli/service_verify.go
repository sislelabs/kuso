package kusoCli

import (
	"fmt"
	"strconv"
	"strings"

	"kuso/pkg/kusoApi"
)

// verifyPatch is the `verify` block the --guard / --verify-* flags of
// `service set` ask for, nil when none was given.
func verifyPatch(changed func(string) bool) (*kusoApi.VerifyPatch, error) {
	if !changed("guard") && !changed("verify-window") && !changed("verify-check") && !serviceSetVerifyChecksClear {
		return nil, nil
	}
	v := &kusoApi.VerifyPatch{}
	if changed("guard") {
		on, err := parseSetOnOff("guard", serviceSetGuard)
		if err != nil {
			return nil, err
		}
		v.Guard = &on
	}
	if changed("verify-window") {
		w := strings.TrimSpace(serviceSetVerifyWindow)
		v.Window = &w
	}
	switch {
	case serviceSetVerifyChecksClear && changed("verify-check"):
		return nil, fmt.Errorf("--verify-checks-clear can't be combined with --verify-check")
	case serviceSetVerifyChecksClear:
		v.Checks = &[]kusoApi.VerifyCheck{}
	case changed("verify-check"):
		checks := make([]kusoApi.VerifyCheck, 0, len(serviceSetVerifyChecks))
		for _, s := range serviceSetVerifyChecks {
			c, err := parseVerifyCheck(s)
			if err != nil {
				return nil, err
			}
			checks = append(checks, c)
		}
		v.Checks = &checks
	}
	return v, nil
}

// parseVerifyCheck reads PATH[=STATUS][#TEXT]: the path, the status it must
// answer (200 when left out) and text the body must contain.
func parseVerifyCheck(s string) (kusoApi.VerifyCheck, error) {
	s = strings.TrimSpace(s)
	rest, text, _ := strings.Cut(s, "#")
	path, status, hasStatus := strings.Cut(rest, "=")
	c := kusoApi.VerifyCheck{Path: strings.TrimSpace(path), Contains: text}
	if !strings.HasPrefix(c.Path, "/") {
		return c, fmt.Errorf("--verify-check %q: start with the path, like /checkout=200#Add to cart", s)
	}
	if hasStatus {
		n, err := strconv.Atoi(strings.TrimSpace(status))
		if err != nil || n < 100 || n > 599 {
			return c, fmt.Errorf("--verify-check %q: %q is not an HTTP status", s, status)
		}
		c.Status = n
	}
	return c, nil
}

// verifyCheckString is parseVerifyCheck's inverse, for listings.
func verifyCheckString(c kusoApi.VerifyCheck) string {
	s := c.Path
	if c.Status != 0 {
		s += "=" + strconv.Itoa(c.Status)
	}
	if c.Contains != "" {
		s += "#" + c.Contains
	}
	return s
}
