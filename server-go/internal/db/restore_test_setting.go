package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

const (
	restoreTestsSetting    = "backup.restoreTests"
	restoreTestSkipSetting = "backup.restoreTestsSkipped"
)

// RestoreTestsOn reports whether the nightly restore tests run. Off until an
// admin turns them on: each one runs a second copy of a database.
func (d *DB) RestoreTestsOn(ctx context.Context) (bool, error) {
	v, err := d.GetSetting(ctx, restoreTestsSetting)
	return v == "true", err
}

func (d *DB) SetRestoreTests(ctx context.Context, on bool, by string) error {
	return d.SetSetting(ctx, restoreTestsSetting, strconv.FormatBool(on), by)
}

// RestoreTestSkip is an addon the last night passed over, and why.
type RestoreTestSkip struct {
	Project string `json:"project"`
	Addon   string `json:"addon"` // CR name
	Reason  string `json:"reason"`
}

// RestoreTestSkips are those of the last night that looked for one to test.
func (d *DB) RestoreTestSkips(ctx context.Context) ([]RestoreTestSkip, error) {
	out := []RestoreTestSkip{}
	raw, err := d.GetSetting(ctx, restoreTestSkipSetting)
	if err != nil || raw == "" {
		return out, err
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("%s: %w", restoreTestSkipSetting, err)
	}
	return out, nil
}

func (d *DB) SetRestoreTestSkips(ctx context.Context, skips []RestoreTestSkip) error {
	raw, err := json.Marshal(skips)
	if err != nil {
		return err
	}
	return d.SetSetting(ctx, restoreTestSkipSetting, string(raw), "system")
}
