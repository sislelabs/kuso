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
// (platformdrift.Run), so an older one is only wrong some time after.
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
	switch it.State {
	case platformdrift.StateOutdated:
		st.Detail = "The control-plane backup CronJob is older than this kuso release" + differs + ", so its dumps may not restore. Apply deploy/postgres-backup.yaml."
		if uptime < deliverGrace {
			st.Healthy = true
			st.Detail = "The control-plane backup CronJob is being updated to this release"
		}
	case platformdrift.StateEdited:
		st.Detail = "The control-plane backup CronJob was edited by hand" + differs + " and no longer runs what this kuso release ships. Review it, then apply deploy/postgres-backup.yaml."
	default:
		st.Detail = "The control-plane backup CronJob couldn't be compared with the one this kuso release ships, so nothing says its dumps restore."
	}
	return st
}
