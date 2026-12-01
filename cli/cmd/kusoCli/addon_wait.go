package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
)

// waitAddonLive blocks until the addon has been up for two polls in a row.
// A server that doesn't report addon states ends the wait at once.
func waitAddonLive(project, addon string, timeout time.Duration) error {
	ok, last := 0, "not listed"
	p := newPoller(5*time.Second, timeout, 24)
	err := p.run("poll addon", func() (*resty.Response, error) {
		return api.GetAddonsForProject(project)
	}, func(body []byte) (bool, error) {
		var addons []map[string]any
		if err := json.Unmarshal(body, &addons); err != nil {
			return false, fmt.Errorf("decode addons: %w", err)
		}
		for _, a := range addons {
			if stripPrefix(resourceName(a), project+"-") != addon {
				continue
			}
			state, detail := addonState(a)
			if state == "" {
				return true, nil
			}
			last = state
			if detail != "" {
				last += ": " + detail
			}
			if state == "live" || state == "external" {
				ok++
				return ok >= 2, nil
			}
		}
		ok = 0
		return false, nil
	})
	if errors.Is(err, errPollTimeout) {
		return &rolloutError{state: "timeout", msg: fmt.Sprintf("%s/%s after %s: %s", project, addon, timeout, last)}
	}
	return err
}

var (
	addonWait        bool
	addonWaitTimeout time.Duration
)

func addAddonWait(c *cobra.Command) {
	c.Flags().BoolVar(&addonWait, "wait", false, "block until the addon is up")
	c.Flags().DurationVar(&addonWaitTimeout, "wait-timeout", 10*time.Minute, "with --wait, how long to wait")
}

func waitAddonIfAsked(project, addon string) error {
	if !addonWait {
		return nil
	}
	addon = strings.TrimPrefix(addon, project+"-")
	if err := waitAddonLive(project, addon, addonWaitTimeout); err != nil {
		return err
	}
	fmt.Printf("addon %s/%s is up\n", project, addon)
	return nil
}
