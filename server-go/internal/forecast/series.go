package forecast

import (
	"fmt"
	"sort"
	"time"

	"kuso/server/internal/db"
)

// Window is how far back the fit looks.
const Window = 7 * 24 * time.Hour

// Volume is the forecast of one database volume.
type Volume struct {
	Namespace string `json:"namespace"`
	PVC       string `json:"pvc"`
	Project   string `json:"project,omitempty"`
	Addon     string `json:"addon,omitempty"`
	Result
}

// Node is the forecast of one node's disk and memory.
type Node struct {
	Node   string `json:"node"`
	Disk   Result `json:"disk"`
	Memory Result `json:"memory"`
}

// Volumes fits every volume in readings (oldest first or not).
func Volumes(readings []db.VolumeUsage, now time.Time) []Volume {
	type key struct{ ns, pvc string }
	groups := map[key][]db.VolumeUsage{}
	for _, r := range readings {
		k := key{r.Namespace, r.PVC}
		groups[k] = append(groups[k], r)
	}
	out := make([]Volume, 0, len(groups))
	for k, rs := range groups {
		last := rs[0]
		samples := make([]Sample, 0, len(rs))
		for _, r := range rs {
			if r.Ts.After(last.Ts) {
				last = r
			}
			samples = append(samples, Sample{At: r.Ts, Used: float64(r.UsedBytes)})
		}
		out = append(out, Volume{Namespace: k.ns, PVC: k.pvc, Project: last.Project, Addon: last.Addon,
			Result: Fit(samples, float64(last.CapacityBytes), now)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].PVC < out[j].PVC
	})
	return out
}

// Nodes fits each node's memory use and reports its disk use. The disk gets
// no "full" date: the kubelet deletes unused images once it passes 85%, so a
// line through a week of deploys says "full in 7 days" about a disk that
// never fills. The node disk alert (health) covers one that really does.
func Nodes(metrics []db.NodeMetric, now time.Time) []Node {
	groups := map[string][]db.NodeMetric{}
	for _, m := range metrics {
		groups[m.Node] = append(groups[m.Node], m)
	}
	out := make([]Node, 0, len(groups))
	for name, ms := range groups {
		last := ms[0]
		var disk, mem []Sample
		for _, m := range ms {
			if m.Ts.After(last.Ts) {
				last = m
			}
			if m.DiskCapacityBytes > 0 {
				disk = append(disk, Sample{At: m.Ts, Used: float64(m.DiskCapacityBytes - m.DiskAvailBytes)})
			}
			if m.MemCapacityBytes > 0 {
				mem = append(mem, Sample{At: m.Ts, Used: float64(m.MemUsedBytes)})
			}
		}
		diskFit := Fit(disk, float64(last.DiskCapacityBytes), now)
		diskFit.FullAt, diskFit.Days = nil, -1
		out = append(out, Node{Node: name,
			Disk:   diskFit,
			Memory: Fit(mem, float64(last.MemCapacityBytes), now)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out
}

// Text is the forecast in words: "full in ~9 days (82% used, +1.2 GiB a
// day)", or "" when nothing is predicted.
func (r Result) Text() string {
	if r.FullAt == nil {
		return ""
	}
	when := fmt.Sprintf("full in ~%d days", r.Days)
	switch r.Days {
	case 0:
		when = "full within a day"
	case 1:
		when = "full in ~1 day"
	}
	pct := 0.0
	if r.Capacity > 0 {
		pct = r.Used / r.Capacity * 100
	}
	return fmt.Sprintf("%s (%.0f%% used, +%s a day)", when, pct, gibText(r.PerDay))
}

// Soon reports a forecast within AlertWithin.
func (r Result) Soon() bool {
	return r.FullAt != nil && r.Days <= int(AlertWithin/(24*time.Hour))
}

func gibText(b float64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", b/(1<<30))
	}
	return fmt.Sprintf("%.0f MiB", b/(1<<20))
}
