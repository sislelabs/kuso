// Package needs is the "Needs you" list: one ranked list of the things a
// person should act on, across every project they can see, each with what
// is wrong, why it matters and the fix. Items are worked out from live
// state on every read, so one closes itself once its condition clears.
// A person can dismiss an item (until it starts over) or snooze it.
package needs

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"kuso/server/internal/playbooks"
)

// Severity orders the list.
type Severity string

const (
	// Critical: users are affected or data is at risk now.
	Critical Severity = "critical"
	// High: it will hurt soon, or a change you made did not land.
	High Severity = "high"
	// Medium: worth doing this week.
	Medium Severity = "medium"
	// Low: housekeeping.
	Low Severity = "low"
)

func (s Severity) rank() int {
	switch s {
	case Critical:
		return 0
	case High:
		return 1
	case Medium:
		return 2
	}
	return 3
}

// Kinds of item.
const (
	KindRolloutFailing = "rollout-failing"
	KindCrashing       = "crashing"
	KindServerErrors   = "server-errors"
	KindBuildFailing   = "build-failing"
	KindCVEBlocked     = "cve-blocked"
	KindBackupFailing  = "backup-failing"
	KindBackupMissing  = "backup-missing"
	KindBackupShrunk   = "backup-shrunk"
	KindRestoreTest    = "restore-test-failed"
	KindRestoreTests   = "restore-tests-off"
	KindCertFailing    = "cert-failing"
	KindDiskFilling    = "disk-filling"
	KindMemoryFilling  = "memory-filling"
	KindAlert          = "alert"
	KindSiteDown       = "site-down"
	KindNodeDown       = "node-down"
	KindPlatform       = "platform"
	KindDrift          = "drift"
	KindUpdate         = "update"
	KindTokenExpiring  = "token-expiring"
	KindSandboxExpires = "sandbox-expiring"
	KindChangeRequest  = "change-request"
	KindSeedFailed     = "seed-failed"
	KindCronFailing    = "cron-failing"
)

// Item is one thing to act on.
type Item struct {
	// ID is stable for as long as the problem lasts; dismissals key on it.
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Severity Severity `json:"severity"`
	// Project is "" for the platform itself, which only instance admins see.
	Project string `json:"project,omitempty"`
	Service string `json:"service,omitempty"`
	Env     string `json:"env,omitempty"`
	Addon   string `json:"addon,omitempty"`
	Node    string `json:"node,omitempty"`
	// Title says what is wrong, Cause why, Impact what happens if nobody
	// acts. Plain words, no Kubernetes terms.
	Title  string     `json:"title"`
	Cause  string     `json:"cause,omitempty"`
	Impact string     `json:"impact,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Fixes  []Fix      `json:"fixes"`
	// Hidden is set only when the caller asked for dismissed items too.
	Hidden *Dismissal `json:"hidden,omitempty"`
	// Episode changes when the problem starts over; a dismissal holds for
	// one episode only.
	Episode string `json:"-"`
	// Self marks an item that is about the caller (their own token), so it
	// is shown to them whatever projects they can see.
	Self string `json:"-"`
}

// Fix is one way to resolve an item.
type Fix struct {
	Label string `json:"label"`
	// Playbook is set when kuso can do it in one click (POST
	// /api/projects/{project}/fixes/{playbook}).
	Playbook playbooks.ID      `json:"playbook,omitempty"`
	Target   *playbooks.Target `json:"target,omitempty"`
	Safe     bool              `json:"safe,omitempty"`
	CLI      string            `json:"cli,omitempty"`
	MCP      string            `json:"mcp,omitempty"`
	// Link is the page in the web UI where the fix lives.
	Link string `json:"link,omitempty"`
	// Note says what the fix needs that kuso can't do, e.g. ssh access.
	Note string `json:"note,omitempty"`
}

// PlaybookFix is a one-click fix; label "" uses the playbook's title.
func PlaybookFix(id playbooks.ID, label string, t playbooks.Target) Fix {
	p, ok := playbooks.Get(id)
	if !ok {
		return Fix{Label: label}
	}
	if label == "" {
		label = p.Title
	}
	return Fix{Label: label, Playbook: id, Target: &t, Safe: p.Safe, CLI: p.CLI(t), MCP: p.MCP(t)}
}

// CommandFix is a fix that is a command to run, not a button.
func CommandFix(label, cli, link string) Fix {
	return Fix{Label: label, CLI: cli, Link: link}
}

// CallAPI gives f the MCP call_api request that does what its command
// does, for an agent with no shell.
func (f Fix) CallAPI(method, path string, body any) Fix {
	b, _ := json.Marshal(map[string]any{"method": method, "path": path, "body": body, "confirm": true})
	f.MCP = "call_api " + string(b)
	return f
}

// ID joins the parts that name an item; empty parts are dropped.
func ID(kind string, parts ...string) string {
	out := []string{kind}
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ":")
}

// Dismissal is one person's decision to stop seeing an item.
type Dismissal struct {
	ItemID  string `json:"-"`
	Episode string `json:"-"`
	// Until is when a snooze ends; nil dismisses the item until it starts
	// over.
	Until *time.Time `json:"until,omitempty"`
}

func (d Dismissal) hides(it Item, now time.Time) bool {
	if d.Until != nil {
		return now.Before(*d.Until)
	}
	return d.Episode == it.Episode
}

// Viewer is who is asking.
type Viewer struct {
	// Admin sees platform items (Project "") and every project.
	Admin bool
	// Projects the viewer can see; ignored for admins.
	Projects map[string]bool
	// Self is the viewer's user id, matched against Item.Self.
	Self string
	// Env, when set, says whether the viewer sees items about environment
	// env of project; an item that names no environment is checked as "".
	Env func(project, env string) bool
}

func (v Viewer) sees(it Item) bool {
	if it.Self != "" {
		return it.Self == v.Self
	}
	if v.Env != nil && !v.Env(it.Project, it.Env) {
		return false
	}
	if v.Admin {
		return true
	}
	return it.Project != "" && v.Projects[it.Project]
}

// View is the answer to one read.
type View struct {
	Items []Item `json:"items"`
	// Hidden counts the items dismissed or snoozed by the viewer.
	Hidden int `json:"hidden"`
	// Total counts every item the viewer may see, before the limit.
	Total int `json:"total"`
	// Partial names the checks that could not be read, so an empty list
	// is never claimed when a source was down.
	Partial []string `json:"partial,omitempty"`
}

// Limit caps one answer: noise is the risk of a list like this.
const Limit = 50

// Select ranks items, keeps the ones v may see, applies v's dismissals and
// caps the result. Duplicates (same ID) keep the more severe one.
func Select(items []Item, v Viewer, dismissed map[string]Dismissal, now time.Time, includeHidden bool, limit int) View {
	if limit <= 0 || limit > Limit {
		limit = Limit
	}
	byID := map[string]int{}
	var seen []Item
	for _, it := range items {
		if !v.sees(it) {
			continue
		}
		if i, ok := byID[it.ID]; ok {
			if it.Severity.rank() < seen[i].Severity.rank() {
				seen[i] = it
			}
			continue
		}
		byID[it.ID] = len(seen)
		seen = append(seen, it)
	}
	Sort(seen)
	out := View{Items: []Item{}}
	for _, it := range seen {
		if d, ok := dismissed[it.ID]; ok && d.hides(it, now) {
			out.Hidden++
			if !includeHidden {
				continue
			}
			d := d
			it.Hidden = &d
		}
		out.Total++
		if len(out.Items) < limit {
			if it.Fixes == nil {
				it.Fixes = []Fix{}
			}
			out.Items = append(out.Items, it)
		}
	}
	return out
}

// Sort orders by severity, then production before other environments,
// then the oldest problem first, then by ID so the order is stable.
func Sort(items []Item) {
	prod := func(it Item) int {
		if it.Env == "" || it.Env == "production" {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(items, func(a, b Item) int {
		if c := cmp.Compare(a.Severity.rank(), b.Severity.rank()); c != 0 {
			return c
		}
		if c := cmp.Compare(prod(a), prod(b)); c != 0 {
			return c
		}
		switch {
		case a.Since != nil && b.Since != nil && !a.Since.Equal(*b.Since):
			return a.Since.Compare(*b.Since)
		case a.Since != nil && b.Since == nil:
			return -1
		case a.Since == nil && b.Since != nil:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// Stale reports the dismissals whose item is no longer open, so a problem
// that clears and comes back is shown again. Only items in projects the
// viewer can see count: a narrower view must not drop the rest.
func Stale(dismissed map[string]Dismissal, open []Item, v Viewer, project func(itemID string) string) []string {
	live := map[string]bool{}
	for _, it := range open {
		live[it.ID] = true
	}
	var out []string
	for id, d := range dismissed {
		if live[id] || d.Until != nil {
			continue
		}
		p := project(id)
		if v.Admin || (p != "" && v.Projects[p]) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
