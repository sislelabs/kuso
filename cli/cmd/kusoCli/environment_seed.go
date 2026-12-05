package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
)

// A database copied into a new environment (--seed-from) is copied in the
// background after the environment exists: until it lands the environment
// runs on an empty database.

type envSeed struct {
	Addon    string `json:"addon"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
	SeededAt string `json:"seededAt"`
}

var (
	environmentAddWait        bool
	environmentAddWaitTimeout time.Duration
)

func envSeedsOf(body []byte) ([]envSeed, error) {
	var g struct {
		Seeds []envSeed `json:"seeds"`
	}
	if err := json.Unmarshal(body, &g); err != nil {
		return nil, fmt.Errorf("decode environment: %w", err)
	}
	return g.Seeds, nil
}

func envSeedLine(s envSeed) string {
	switch s.State {
	case "running":
		return s.Addon + ": copying data (the environment runs on an empty database until it lands)"
	case "succeeded":
		if s.SeededAt != "" {
			return s.Addon + ": data copied " + relativeAge(s.SeededAt)
		}
		return s.Addon + ": data copied"
	case "failed":
		return s.Addon + ": the data copy failed: " + printableText(s.Reason)
	}
	return s.Addon + ": " + s.State
}

// seedEnvAfterAdd tells what `environment add --seed-from` started and,
// with --wait, blocks until each copy has landed or failed.
func seedEnvAfterAdd(project, env, from string) error {
	resp, err := api.GetEnvGroup(project, env)
	var seeds []envSeed
	if err == nil && resp.IsSuccess() {
		seeds, _ = envSeedsOf(resp.Body())
	}
	if len(seeds) == 0 {
		fmt.Printf("copying %s's database into %s in the background; until it lands %s runs on an empty database\n", from, env, env)
	}
	for _, s := range seeds {
		fmt.Printf("copying %s's data into %s in the background; until it lands %s runs on an empty database\n", from, s.Addon, env)
	}
	if !environmentAddWait {
		fmt.Printf("follow it with: kuso environment get %s %s (or add --wait)\n", project, env)
		return nil
	}
	return waitEnvSeeds(project, env, environmentAddWaitTimeout)
}

// waitEnvSeeds blocks until no database of the environment is still being
// copied; a failed copy is an error.
func waitEnvSeeds(project, env string, timeout time.Duration) error {
	var last []envSeed
	p := newPoller(5*time.Second, timeout, 24)
	err := p.run("poll environment", func() (*resty.Response, error) {
		return api.GetEnvGroup(project, env)
	}, func(body []byte) (bool, error) {
		seeds, err := envSeedsOf(body)
		if err != nil {
			return false, err
		}
		last = seeds
		for _, s := range seeds {
			if s.State == "running" {
				return false, nil
			}
		}
		return true, nil
	})
	if errors.Is(err, errPollTimeout) {
		return &exitError{msg: fmt.Sprintf("the data copy into %s/%s is still running after %s; follow it with 'kuso environment get %s %s'", project, env, timeout, project, env), code: 1}
	}
	if err != nil {
		return err
	}
	var failed []string
	for _, s := range last {
		fmt.Println(envSeedLine(s))
		if s.State == "failed" {
			failed = append(failed, s.Addon)
		}
	}
	if len(failed) > 0 {
		return &exitError{msg: fmt.Sprintf("the data copy into %s failed; %s runs on an empty or partial database", strings.Join(failed, ", "), env), code: 1}
	}
	return nil
}
