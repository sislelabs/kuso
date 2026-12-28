// Package pkgupdates surfaces host-OS package-update advisories.
//
// The probe DaemonSet (deploy/pkg-probe.yaml) inspects each node's host
// package manager and writes a compact JSON summary to the node's
// kuso.sislelabs.com/pkg-updates annotation. This package reads those
// annotations on a timer, exposes a per-node view to the HTTP layer
// (the nodes-page advisory), and emits a warn-severity notify event
// when a node gains a FRESH advisory.
//
// "Fresh" is edge-triggered + restart-safe: we record the last-notified
// checkedAt per node in the Setting kv table, so a kuso-server restart
// does NOT re-page an advisory we already announced. (This is the
// explicit fix for the per-restart-spam class the backup alert hit.)
// Severity is warn — an operator who hasn't patched yet shouldn't get
// @here-paged every cycle; notify.mentionFor only defaults error events
// to @here.
package pkgupdates

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"kuso/server/internal/notify"
)

// Annotation is the node annotation key the probe writes.
const Annotation = "kuso.sislelabs.com/pkg-updates"

// aggregateNotifiedKey holds the UTC date (YYYY-MM-DD) of the last
// host-updates digest and the nodes it covered (digestState). One key for
// the whole cluster: the digest is one summary across all nodes.
const aggregateNotifiedKey = "pkgupdates.aggregate.lastNotified"

// Advisory is the parsed per-node package-update summary. Mirrors the
// probe's JSON payload plus the node name.
type Advisory struct {
	Node           string   `json:"node"`
	Count          int      `json:"count"`
	RebootRequired bool     `json:"rebootRequired"`
	PkgMgr         string   `json:"pkgMgr"`
	Sample         []string `json:"sample"`
	CheckedAt      string   `json:"checkedAt"`
	// Present is false when the node has no probe annotation yet (probe
	// hasn't run, or node just joined). The UI renders this as
	// "checking…" rather than "0 updates".
	Present bool `json:"present"`
	// Apply is the in-flight/last apply lifecycle for this node (empty
	// Phase when no apply has run). Lets the UI show running/rebooting/
	// done/failed and gate a second apply.
	Apply ApplyState `json:"apply"`
}

// HasUpdates reports whether this advisory represents actionable
// updates (a supported pkg manager with a positive count).
func (a Advisory) HasUpdates() bool {
	return a.supported() && a.Count > 0
}

func (a Advisory) supported() bool {
	return a.Present && a.PkgMgr != "" && a.PkgMgr != "unsupported"
}

// Pending reports whether the node has updates to install, or installed ones
// that only take effect after a reboot.
func (a Advisory) Pending() bool {
	return a.HasUpdates() || (a.supported() && a.RebootRequired)
}

// ParseAnnotation decodes a node's pkg-updates annotation value into an
// Advisory. An empty value (no annotation) yields Present=false, not an
// error — a not-yet-probed node is a normal state, not a failure.
func ParseAnnotation(node, raw string) Advisory {
	a := Advisory{Node: node}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return a
	}
	var p struct {
		Count          int      `json:"count"`
		RebootRequired bool     `json:"rebootRequired"`
		PkgMgr         string   `json:"pkgMgr"`
		Sample         []string `json:"sample"`
		CheckedAt      string   `json:"checkedAt"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		// Malformed annotation → treat as not-present rather than
		// surfacing garbage. The probe re-writes a clean value next tick.
		return a
	}
	a.Present = true
	a.Count = p.Count
	a.RebootRequired = p.RebootRequired
	a.PkgMgr = p.PkgMgr
	a.Sample = p.Sample
	a.CheckedAt = p.CheckedAt
	return a
}

// digestEvery repeats a digest nobody acted on.
const digestEvery = 7 * 24 * time.Hour

// digestState is what the last digest said: "2026-12-22 node-a node-b*",
// where * marks a node that also needs a reboot. Older servers stored the
// date alone, which leaves known false.
type digestState struct {
	date  string
	nodes map[string]bool // -> needs a reboot
	known bool
}

func parseDigestState(s string) digestState {
	date, rest, known := strings.Cut(s, " ")
	st := digestState{date: date, nodes: map[string]bool{}, known: known}
	for _, n := range strings.Fields(rest) {
		name := strings.TrimSuffix(n, "*")
		st.nodes[name] = name != n
	}
	return st
}

func (s digestState) String() string {
	out := s.date + " "
	for i, n := range slices.Sorted(maps.Keys(s.nodes)) {
		if i > 0 {
			out += " "
		}
		if out += n; s.nodes[n] {
			out += "*"
		}
	}
	return out
}

// nextDigest compares the pending nodes to what the last digest said.
// It is sent when a node or a needed reboot is new, and again after a week
// if nothing was done; the same list every day is noise. next is what to
// remember either way.
func nextDigest(now time.Time, last digestState, all []Advisory) (send bool, next digestState) {
	next = digestState{date: last.date, nodes: map[string]bool{}, known: true}
	grew := false
	for _, a := range all {
		reboot, before := last.nodes[a.Node]
		switch {
		case a.Pending():
			next.nodes[a.Node] = a.RebootRequired
			grew = grew || !before || (a.RebootRequired && !reboot)
		case !a.Present && before: // not probed right now
			next.nodes[a.Node] = reboot
		}
	}
	if len(next.nodes) == 0 {
		return false, next
	}
	sent, err := time.Parse(time.DateOnly, last.date)
	if send = err != nil || now.Sub(sent) >= digestEvery || (last.known && grew); send {
		next.date = now.UTC().Format(time.DateOnly)
	}
	return send, next
}

// nodesURL is the in-app nodes page, where updates are reviewed and applied.
const nodesURL = "/settings/nodes"

// aggregateTitleBody renders the digest copy for every node
// that currently has something pending. advisories must be pre-filtered
// to Pending()==true and non-empty (the caller checks). The body
// is one line per node.
func aggregateTitleBody(advisories []Advisory) (title, body string) {
	reboots, patches := 0, 0
	for _, a := range advisories {
		if a.Count > 0 {
			patches++
		}
		if a.RebootRequired {
			reboots++
		}
	}
	n := len(advisories)
	need := " need"
	if n == 1 {
		need = " needs"
	}
	title = "⚠ " + notify.Plural(n, "node") + need + " host updates"
	switch {
	case patches == 0:
		title = "⚠ " + notify.Plural(n, "node") + need + " a reboot to finish host updates"
	case reboots == n:
		title += " and a reboot"
	case reboots > 0:
		title += ", " + itoa(reboots) + " also a reboot"
	}
	for _, a := range advisories {
		// The probe reports a total count only (no security split), so
		// the count is what gets bolded.
		if a.Count == 0 {
			body += "• **" + a.Node + "** — updates installed · reboot required\n"
			continue
		}
		line := "• **" + a.Node + "** — **" + itoa(a.Count) + "** update"
		if a.Count != 1 {
			line += "s"
		}
		if a.RebootRequired {
			line += " · reboot required"
		}
		if len(a.Sample) > 0 {
			line += " — e.g. " + strings.Join(a.Sample, ", ")
		}
		body += line + "\n"
	}
	return title, strings.TrimSpace(body)
}

// digestEvent is the node.updates-available card.
func digestEvent(advisories []Advisory) notify.Event {
	title, body := aggregateTitleBody(advisories)
	return notify.Event{
		Type:        notify.EventNodeUpdatesAvailable,
		Timestamp:   time.Now().UTC(),
		Title:       title,
		Description: body,
		Body:        body,
		URL:         nodesURL,
		// warn, NOT error: unpatched nodes are informational, not a page.
		// notify.mentionFor only @here-pings error events.
		Severity: "warn",
		Links:    []notify.EventLink{{Label: "Nodes", URL: nodesURL}},
	}
}

// updatesDoneEvent closes the digest: no node has updates or a reboot left.
func updatesDoneEvent() notify.Event {
	msg := "No node has pending host package updates or needs a reboot."
	return notify.Event{
		Type: notify.EventNodeUpdatesAvailable, Severity: "info", URL: nodesURL,
		Title: "✓ Hosts are up to date", Description: msg, Body: msg,
		Extra: map[string]string{"state": "resolved"},
	}
}

// ApplyState is the parsed pkg-apply-state annotation: where a node is
// in the patch/reboot lifecycle. Phase ∈
// running|draining|rebooting|settling|done|failed. `settling` is the
// post-reboot window where the node is back + uncordoned but we keep
// sweeping pods the reboot stranded in Unknown before declaring done.
type ApplyState struct {
	Phase string `json:"phase"`
	At    string `json:"at"`
	Log   string `json:"log"`
}

// parseApplyState decodes the apply-state annotation; empty/malformed →
// zero ApplyState (Phase "").
func parseApplyState(raw string) ApplyState {
	var s ApplyState
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return s
	}
	_ = json.Unmarshal([]byte(raw), &s)
	return s
}

// notifyApplyDone builds the "patch+reboot finished" notification.
func notifyApplyDone(node, cordoned string) notify.Event {
	desc := "Patched and rebooted — back online" + cordoned + "."
	return notify.Event{
		Type:        notify.EventNodeUpdatesApplied,
		Timestamp:   time.Now().UTC(),
		Title:       "✓ Host updates applied · " + node,
		Description: desc,
		Body:        "Node " + node + " finished applying host package updates and is back online.",
		URL:         nodesURL,
		Severity:    "info",
		Extra:       map[string]string{"node": node},
		Links:       []notify.EventLink{{Label: "Nodes", URL: nodesURL}},
	}
}

// notifyRebootNotObserved alerts that a patch+reboot never rebooted and
// the node was left cordoned.
func notifyRebootNotObserved(node, reason string) notify.Event {
	return notify.Event{
		Type:        notify.EventNodeUpdatesApplied,
		Timestamp:   time.Now().UTC(),
		Title:       "Host update reboot not observed · " + node,
		Description: reason,
		Body:        "Node " + node + " was patched but did not reboot. It is still cordoned.",
		URL:         nodesURL,
		Severity:    "error",
		Extra:       map[string]string{"node": node},
		Links:       []notify.EventLink{{Label: "Nodes", URL: nodesURL}},
	}
}

// itoa is a tiny strconv.Itoa to avoid the import for one call.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
