package pkgupdates

import (
	"testing"
	"time"

	"kuso/server/internal/notify"
)

func TestParseAnnotation(t *testing.T) {
	t.Parallel()

	// Empty → not present, not an error.
	if a := ParseAnnotation("n1", ""); a.Present || a.HasUpdates() {
		t.Errorf("empty annotation should be not-present: %+v", a)
	}
	// Malformed JSON → not present (probe rewrites next tick).
	if a := ParseAnnotation("n1", "{not json"); a.Present {
		t.Errorf("malformed annotation should be not-present: %+v", a)
	}

	raw := `{"count":50,"rebootRequired":true,"pkgMgr":"apt",` +
		`"sample":["base-files 1->2","coreutils 9.4->9.5"],"checkedAt":"2026-06-01T18:30:32Z"}`
	a := ParseAnnotation("server2", raw)
	if !a.Present || a.Count != 50 || !a.RebootRequired || a.PkgMgr != "apt" {
		t.Errorf("parse: %+v", a)
	}
	if len(a.Sample) != 2 || a.CheckedAt != "2026-06-01T18:30:32Z" {
		t.Errorf("parse sample/checkedAt: %+v", a)
	}
	if !a.HasUpdates() {
		t.Error("50 apt updates should be HasUpdates")
	}
}

func TestHasUpdates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		a    Advisory
		want bool
	}{
		{"not present", Advisory{Present: false, Count: 5, PkgMgr: "apt"}, false},
		{"zero count", Advisory{Present: true, Count: 0, PkgMgr: "apt"}, false},
		{"unsupported os", Advisory{Present: true, Count: 9, PkgMgr: "unsupported"}, false},
		{"empty pkgmgr", Advisory{Present: true, Count: 9, PkgMgr: ""}, false},
		{"real updates", Advisory{Present: true, Count: 7, PkgMgr: "apt"}, true},
	}
	for _, tc := range cases {
		if got := tc.a.HasUpdates(); got != tc.want {
			t.Errorf("%s: HasUpdates = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The digest goes out when a node or a needed reboot is new and once a week
// otherwise, not every day; what it said survives a restart as one string.
func TestNextDigest(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	n := func(name string, count int, reboot bool) Advisory {
		return Advisory{Node: name, Count: count, RebootRequired: reboot, PkgMgr: "apt", Present: true}
	}
	for _, c := range []struct {
		name, last string
		all        []Advisory
		send       bool
		next       string
	}{
		{"never sent", "", []Advisory{n("a", 2, false)}, true, "2026-12-22 a"},
		{"same as yesterday", "2026-12-21 a b*", []Advisory{n("b", 9, true), n("a", 3, false)}, false, "2026-12-21 a b*"},
		{"another node", "2026-12-21 a", []Advisory{n("a", 2, false), n("b", 1, false)}, true, "2026-12-22 a b"},
		{"now a reboot too", "2026-12-21 a", []Advisory{n("a", 2, true)}, true, "2026-12-22 a*"},
		{"one was patched", "2026-12-21 a b", []Advisory{n("a", 2, false), n("b", 0, false)}, false, "2026-12-21 a"},
		{"not probed", "2026-12-21 a b", []Advisory{n("a", 2, false), {Node: "b"}}, false, "2026-12-21 a b"},
		{"a week later", "2026-12-15 a", []Advisory{n("a", 2, false)}, true, "2026-12-22 a"},
		{"stored by an older server", "2026-12-21", []Advisory{n("a", 2, false)}, false, "2026-12-21 a"},
		{"patched, reboot outstanding", "2026-12-21 a*", []Advisory{n("a", 0, true)}, false, "2026-12-21 a*"},
		{"patched without the reboot", "2026-12-21 a", []Advisory{n("a", 0, true)}, true, "2026-12-22 a*"},
		{"all patched", "2026-12-21 a", []Advisory{n("a", 0, false)}, false, "2026-12-21 "},
	} {
		send, next := nextDigest(day, parseDigestState(c.last), c.all)
		if send != c.send || next.String() != c.next {
			t.Errorf("%s: send=%v next=%q, want %v %q", c.name, send, next, c.send, c.next)
		}
	}
}

// TestAggregateTitleBody pins the digest copy: one event listing every
// node with pending updates, count-led, with a per-node line.
func TestAggregateTitleBody(t *testing.T) {
	t.Parallel()
	advs := []Advisory{
		{Node: "server2", Count: 11, RebootRequired: true, Sample: []string{"base-files 1->2"}},
		{Node: "tickero-node", Count: 4, RebootRequired: true},
	}
	title, body := aggregateTitleBody(advs)
	if title != "⚠ 2 nodes need host updates and a reboot" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{
		"• **server2** — **11** updates · reboot required",
		"• **tickero-node** — **4** updates · reboot required",
		"base-files 1->2",
	} {
		if !contains(body, want) {
			t.Errorf("body = %q, want to contain %q", body, want)
		}
	}

	title, rebootOnly := aggregateTitleBody([]Advisory{{Node: "n", RebootRequired: true}})
	if title != "⚠ 1 node needs a reboot to finish host updates" || !contains(rebootOnly, "**n** — updates installed · reboot required") {
		t.Errorf("reboot only: %q %q", title, rebootOnly)
	}

	// Single node, singular wording, no reboot.
	title, body2 := aggregateTitleBody([]Advisory{{Node: "n", Count: 1}})
	if title != "⚠ 1 node needs host updates" {
		t.Errorf("single-node title wrong: %q", title)
	}
	if contains(body2, "reboot required") {
		t.Errorf("should not mention reboot when none required: %q", body2)
	}
	if !contains(body2, "**n** — **1** update") || contains(body2, "1 updates") {
		t.Errorf("singular per-node line wrong: %q", body2)
	}
}

// TestDigestAndAppliedCards: both host-update cards follow the title
// grammar and link the nodes page (URL + "Nodes" link).
func TestDigestAndAppliedCards(t *testing.T) {
	t.Parallel()
	d := digestEvent([]Advisory{{Node: "a", Count: 2}, {Node: "b", Count: 1}})
	if d.Title != "⚠ 2 nodes need host updates" {
		t.Errorf("digest Title = %q", d.Title)
	}
	if d.Severity != "warn" || d.Description == "" || d.Description != d.Body {
		t.Errorf("digest severity/description = %q / %q", d.Severity, d.Description)
	}
	a := notifyApplyDone("server2", " and uncordoned")
	if a.Title != "✓ Host updates applied · server2" || a.Severity != "info" {
		t.Errorf("applied Title/Severity = %q / %q", a.Title, a.Severity)
	}
	for name, ev := range map[string]struct {
		URL   string
		Links []notify.EventLink
	}{"digest": {d.URL, d.Links}, "applied": {a.URL, a.Links}} {
		if ev.URL != "/settings/nodes" {
			t.Errorf("%s URL = %q", name, ev.URL)
		}
		if len(ev.Links) != 1 || ev.Links[0] != (notify.EventLink{Label: "Nodes", URL: "/settings/nodes"}) {
			t.Errorf("%s Links = %+v", name, ev.Links)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestParseApplyState(t *testing.T) {
	t.Parallel()
	if s := parseApplyState(""); s.Phase != "" {
		t.Errorf("empty → %+v, want zero", s)
	}
	if s := parseApplyState("{garbage"); s.Phase != "" {
		t.Errorf("malformed → %+v, want zero", s)
	}
	s := parseApplyState(`{"phase":"rebooting","at":"2026-06-01T00:00:00Z","log":"patched"}`)
	if s.Phase != "rebooting" || s.Log != "patched" {
		t.Errorf("parse: %+v", s)
	}
}
