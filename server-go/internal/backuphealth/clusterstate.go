package backuphealth

import (
	"context"
	"time"

	"kuso/server/internal/clusterstate"
	"kuso/server/internal/kube"
)

// ClusterStateStatus reports the daily archive of CRs and Secrets.
type ClusterStateStatus struct {
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
	Healthy       bool   `json:"healthy"`
	Detail        string `json:"detail,omitempty"`
}

// processStart: the first archive is taken minutes after a leader starts,
// so "none yet" is only a failure some time after that.
var processStart = time.Now()

const firstArchiveGrace = 2 * time.Hour

func computeClusterState(ctx context.Context, kc *kube.Client, ns string, now time.Time) (ClusterStateStatus, error) {
	last, err := clusterstate.ReadLastRun(ctx, kc, ns)
	if err != nil {
		return ClusterStateStatus{}, err
	}
	return judgeClusterState(last, now, now.Sub(processStart)), nil
}

func judgeClusterState(last clusterstate.LastRun, now time.Time, uptime time.Duration) ClusterStateStatus {
	st := ClusterStateStatus{LastSuccessAt: last.At, Healthy: true}
	at, err := time.Parse(time.RFC3339, last.At)
	switch {
	case last.Error != "" && (err != nil || now.Sub(at) > StaleAfter):
		st.Healthy, st.Detail = false, last.Error
	case err != nil && uptime < firstArchiveGrace:
		st.Detail = "the first archive is taken within minutes of kuso-server starting"
	case err != nil:
		st.Healthy, st.Detail = false, "none has been uploaded yet"
	case now.Sub(at) > StaleAfter:
		st.Healthy, st.Detail = false, "the last one is from "+last.At
	case last.Error != "":
		st.Detail = "the last attempt failed: " + last.Error
	}
	return st
}
