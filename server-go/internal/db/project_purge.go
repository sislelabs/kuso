package db

import (
	"context"
	"errors"
	"fmt"
)

// PurgeProjectState deletes the project-scoped rows that would otherwise
// re-attach to a new project created under the same name: alert rules,
// runtime logs, error events, uptime state, env-var hints, and the
// vulnerability policy/ignores/inventory/alert record (an inherited "off"
// policy or ignore would silently weaken the new project's gate), its
// change requests, recycle bin entries, staged edits, notifications, preview
// reviews, rehearsals, usage samples and what users kept about it. Build
// history has its own deleters (DeleteBuildRecordsForProject /
// DeleteBuildLogsForProject). Every table is attempted; failures are joined.
func (d *DB) PurgeProjectState(ctx context.Context, project string) error {
	var errs []error
	for _, table := range []string{"AlertRule", "LogLine", "HttpRequest", "ErrorEvent", "UptimeState", "DeployVerdict", "EnvHint", "VulnPolicy", "VulnIgnore", "VulnImage", "ChangeRequest", "TrashItem",
		"StagedChange", "NotificationEvent", "PreviewReview", "NeedsDismissal", "UserProjectPref", "PreRestoreSnapshot", "RestoreTest", "ProjectMetric", "ServiceUsage", "VolumeUsage", "ServiceRename"} {
		if _, err := d.ExecContext(ctx, `DELETE FROM "`+table+`" WHERE "project"=$1`, project); err != nil {
			errs = append(errs, fmt.Errorf("purge %s: %w", table, err))
		}
	}
	// The rehearsal worker still has to remove what an uncleaned one made.
	if _, err := d.ExecContext(ctx, `DELETE FROM "ReleaseRehearsal" WHERE "project"=$1 AND "cleaned"`, project); err != nil {
		errs = append(errs, fmt.Errorf("purge ReleaseRehearsal: %w", err))
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "VulnNotified"
		WHERE starts_with("ownerKey", 'service:' || $1 || '/') OR starts_with("ownerKey", 'addon:' || $1 || '/')`, project); err != nil {
		errs = append(errs, fmt.Errorf("purge VulnNotified: %w", err))
	}
	return errors.Join(errs...)
}
