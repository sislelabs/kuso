package backuphealth

import (
	"strings"
	"time"

	"kuso/server/internal/platformdrift"
)

// ManifestStatus reports whether the control-plane backup CronJob runs what
// this release ships. A run of an older script can succeed and upload a
// dump this release can't restore.
type ManifestStatus struct {
	State   string   `json:"state"`
	Fields  []string `json:"fields,omitempty"`
	Healthy bool     `json:"healthy"`
	Detail  string   `json:"detail,omitempty"`
}

// deliverGrace: a new leader updates the CronJob right after it starts
// (platformdrift.Deliverer), so an older one is only wrong some time after.
const deliverGrace = 10 * time.Minute

func judgeManifest(it platformdrift.Item, uptime time.Duration) ManifestStatus {
	st := ManifestStatus{State: string(it.State), Fields: it.Fields, Healthy: it.State == platformdrift.StateCurrent}
	if st.Healthy {
		return st
	}
	differs := ""
	if len(it.Fields) > 0 {
		differs = " (" + strings.Join(it.Fields, ", ") + ")"
	}
	const older = "The control-plane backup CronJob is older than this kuso release"
	switch it.State {
	case platformdrift.StatePending:
		st.Detail = older + differs + " and will be updated within a minute."
		if uptime < deliverGrace {
			st.Healthy = true
			st.Detail = "The control-plane backup CronJob is being updated to this release"
		}
	case platformdrift.StateOutdated:
		st.Detail = older + differs + ", so its dumps may not restore. Apply deploy/postgres-backup.yaml."
	case platformdrift.StateFailed:
		st.Detail = older + differs + " and could not be updated: " + it.Detail + ". Try again with `kuso upgrade resolve cronjob/" + it.Name + " --retry`."
	case platformdrift.StateConflict:
		st.Detail = "The control-plane backup CronJob was edited by hand" + differs + " where this kuso release changed it, so it wasn't updated. Decide with `kuso upgrade resolve cronjob/" + it.Name + " --keep-mine` or `--take-release`."
	case platformdrift.StateEdited:
		// Detail is set when an update failed and somebody chose to stay on
		// the older script; otherwise it is this cluster's schedule or sizes.
		st.Healthy = it.Detail == ""
		if !st.Healthy {
			st.Detail = older + differs + ", so its dumps may not restore. Try the update again with `kuso upgrade resolve cronjob/" + it.Name + " --retry`."
		}
	default:
		st.Detail = "The control-plane backup CronJob couldn't be compared with the one this kuso release ships, so nothing says its dumps restore."
	}
	return st
}
