package notify

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/failures"
)

func embedOf(p map[string]any) map[string]any {
	return p["embeds"].([]any)[0].(map[string]any)
}

func TestDiscordPayload_AddonCrashedNoDuplicateFields(t *testing.T) {
	t.Parallel()
	e := AddonCrashed("shop", "db", "postgres", "shop-db-0", "CrashLoopBackOff", "", 3)
	e.Timestamp = time.Now()
	got := fieldsOf(embedOf(discordPayload(e, "")))
	if len(got) != 1 || got[0]["value"] != "`CrashLoopBackOff` · 3 restarts" {
		t.Fatalf("fields %v, want one facts line (addon + kind are in the title; Extra never renders)", got)
	}
	if e.Title != "✗ Addon crashing · shop/db (postgres)" {
		t.Errorf("title %q", e.Title)
	}
}

func TestDiscordPayload_EmbedWithin6000(t *testing.T) {
	t.Parallel()
	// Description and log are capped, so only an unbounded diagnosis plus
	// a huge footer, facts row and labeled block can overflow the embed.
	fields := make([]EventField, 0, 20)
	for i := 0; i < 10; i++ {
		fields = append(fields,
			EventField{Name: strings.Repeat("n", 200), Value: strings.Repeat("v", 1000)},
			EventField{Name: "f", Value: strings.Repeat("i", 1000), Inline: true})
	}
	e := Event{
		Type: EventBuildFailed, Timestamp: time.Now(), Severity: "error",
		Title:       strings.Repeat("t", 300),
		Description: strings.Repeat("d", 3500),
		LogTail:     strings.Repeat("l", 3000),
		Fields:      fields,
		Links:       []EventLink{{Label: "Logs", URL: "https://k.example.com/logs"}},
		Classification: &failures.Classification{
			Kind: failures.KindOOM, Summary: strings.Repeat("s", 3000),
		},
		Footer: strings.Repeat("f", 2048),
	}
	em := embedOf(discordPayload(e, ""))
	total := len([]rune(em["title"].(string)))
	if d, ok := em["description"].(string); ok {
		total += len([]rune(d))
	}
	for _, f := range fieldsOf(em) {
		total += len([]rune(f["name"].(string))) + len([]rune(f["value"].(string)))
	}
	total += len([]rune(em["footer"].(map[string]any)["text"].(string)))
	if total > discordEmbedMaxChars {
		t.Fatalf("embed has %d chars, Discord cap is %d", total, discordEmbedMaxChars)
	}
	fs := fieldsOf(em)
	if len(fs) == 0 || !strings.Contains(fs[len(fs)-1]["value"].(string), "[Logs](") {
		t.Errorf("the facts + links row must survive trimming: %+v", fs)
	}
}

func TestDiscordColor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		e    Event
		want int
	}{
		{Event{Type: EventBuildFailed, Severity: "error"}, 0xEF4444},
		{Event{Type: EventPodCrashed, Severity: "warn"}, 0xF59E0B},
		{Event{Type: EventBuildSucceeded, Severity: "info"}, 0x10B981},
		{Event{Type: EventBuildCancelled, Severity: "info"}, 0x9CA3AF},
		{Event{Type: EventRunStarted, Severity: "info"}, 0x40476D},
	}
	for _, tc := range cases {
		if got := discordColor(tc.e); got != tc.want {
			t.Errorf("%s/%s: colour %#x, want %#x", tc.e.Type, tc.e.Severity, got, tc.want)
		}
	}
	if got := slackColor(Event{Type: EventBuildFailed, Severity: "error"}); got != "#EF4444" {
		t.Errorf("slack error colour %s, want #EF4444", got)
	}
}

func TestPlainSummary_FieldsAndLogTail(t *testing.T) {
	t.Setenv("KUSO_PUBLIC_URL", "https://kuso.example.com")
	lines := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		lines = append(lines, "line-"+string(rune('a'+i)))
	}
	e := Event{
		Type: EventBuildFailed, Severity: "error", Timestamp: time.Now(),
		Title: "Build failed", Project: "shop", URL: "/projects/shop",
		Fields:  []EventField{{Name: "Ref", Value: "main"}},
		LogTail: strings.Join(lines, "\n"),
	}
	out := plainSummary(e, 0)
	if !strings.Contains(out, "Ref: main") {
		t.Errorf("fields missing: %q", out)
	}
	if !strings.Contains(out, "line-t") || strings.Contains(out, "line-a\n") {
		t.Errorf("want only the last log lines: %q", out)
	}
	// Tight limit: logs give way, the URL footer survives.
	short := plainSummary(e, 150)
	if n := len([]rune(short)); n > 150 {
		t.Errorf("limit ignored: %d runes", n)
	}
	if !strings.HasSuffix(short, "https://kuso.example.com/projects/shop") {
		t.Errorf("URL footer cut: %q", short)
	}
}

func TestSlackPayload_FooterOverride(t *testing.T) {
	t.Parallel()
	e := NodeRecovered("node-1", 0)
	e.Footer = "custom footer"
	att := slackPayload(e, markupSlack)["attachments"].([]map[string]any)[0]
	if att["footer"] != "custom footer" {
		t.Errorf("footer %v, want the event's Footer override", att["footer"])
	}
}

func TestPodCrashed_EnvInURL(t *testing.T) {
	t.Parallel()
	e := PodCrashed(PodCrash{Project: "shop", Service: "web", Env: "preview-pr-7", Pod: "web-abc", Reason: "CrashLoopBackOff", Restarts: 1})
	if e.URL != "/projects/shop/services/web?env=preview-pr-7" {
		t.Errorf("url %q", e.URL)
	}
	if e.Title != "✗ Crashing · shop/web → preview-pr-7" {
		t.Errorf("title %q", e.Title)
	}
}

// H: only production failures page (@here by default); a preview crash
// is capped at warn.
func TestPodCrashed_SeverityByEnv(t *testing.T) {
	t.Parallel()
	for env, want := range map[string]string{"production": "error", "": "error", "staging": "warn", "preview-pr-7": "warn"} {
		e := PodCrashed(PodCrash{Project: "p", Service: "s", Env: env, Reason: "CrashLoopBackOff"})
		if e.Severity != want {
			t.Errorf("env %q: severity %q, want %q", env, e.Severity, want)
		}
	}
}

func TestAlertURL(t *testing.T) {
	t.Parallel()
	if got := AlertURL("shop", "web"); got != "/projects/shop/services/web" {
		t.Errorf("service alert url %q", got)
	}
	if got := AlertURL("shop", ""); got != "/projects/shop" {
		t.Errorf("project alert url %q", got)
	}
	if got := AlertURL("", ""); got != "/settings/alerts" {
		t.Errorf("global alert url %q", got)
	}
}

func TestDiscordPayload_RunTerminalEventsNameWhoStartedIt(t *testing.T) {
	t.Parallel()
	cmd := []string{"sh", "-c", "seed"}
	for _, tc := range []struct {
		e    Event
		want string
	}{
		{RunFailed("acornshop", "acornshop", "production", "r1", cmd, "sam", "Job has reached the specified backoff limit", 19000), "by sam"},
		{RunSucceeded("acornshop", "acornshop", "r1", cmd, "sam", 19000), "by sam"},
		{RunFailed("acornshop", "acornshop", "production", "r1", cmd, "", "boom", 0), "by system"},
	} {
		tc.e.Timestamp = time.Now()
		var vals []string
		for _, f := range fieldsOf(embedOf(discordPayload(tc.e, ""))) {
			vals = append(vals, f["value"].(string))
		}
		if !strings.Contains(strings.Join(vals, " | "), tc.want) {
			t.Errorf("%s: fields %q lack %q", tc.e.Title, vals, tc.want)
		}
	}
}

func TestRunFailed_LeadsWithErrorAndHidesPasswords(t *testing.T) {
	t.Parallel()
	cmd := []string{"psql", "postgres://admin:hunter2@db.example.com/prod", "-c", "select 1"}
	for env, want := range map[string]string{
		"production": "@here Run failed · shop/web → production: The command exited with code 2",
		"staging":    "",
	} {
		e := RunFailed("shop", "web", env, "r1", cmd, "sam", "the command exited with code 2", 0)
		p := discordPayload(e, mentionFor(e, nil))
		raw, _ := json.Marshal(p)
		if strings.Contains(string(raw), "hunter2") {
			t.Errorf("%s: password on the card: %s", env, raw)
		}
		if got, _ := p["content"].(string); got != want {
			t.Errorf("%s: ping %q, want %q", env, got, want)
		}
		if title := embedOf(p)["title"]; title != "✗ Run failed · shop/web → "+env {
			t.Errorf("title %q", title)
		}
	}
	e := RunFailed("shop", "web", "", "r1", []string{cmd[0] + " " + cmd[1]}, "", `the command could not be started: exec: "psql postgres://admin:hunter2@db/prod": not found`, 0)
	if raw, _ := json.Marshal(e); strings.Contains(string(raw), "hunter2") {
		t.Errorf("password in the event: %s", raw)
	}
}

// A phone shows the message line and, below it, the card's title and first
// lines: what broke, where and why must be in them.
func TestDiscordPayload_ReadsOnAPhone(t *testing.T) {
	t.Parallel()
	at := time.Now()
	addon := func(p string) VulnOwner { return VulnOwner{Kind: "addon", Project: p, Addon: "s3"} }
	crit := VulnItem{VulnID: "CVE-1", Severity: "CRITICAL", PkgName: "openssl", FixedVersion: "3.1"}
	high := VulnItem{VulnID: "CVE-2", Severity: "HIGH", PkgName: "curl", FixedVersion: "8"}
	for _, tc := range []struct {
		e                 Event
		push, title, desc string // push "" = no ping
	}{
		{PlatformUnhealthy("kuso-operator", "kuso-operator-system", "ran out of memory 3 times in 15 min", at),
			"@here Platform · kuso-operator unhealthy: ran out of memory 3 times in 15 min", "✗ Platform · kuso-operator unhealthy", ""},
		{IngressDown("Traefik", "No requests reached any app for 5 min."),
			"@here Ingress down · Traefik: No requests reached any app for 5 min.", "✗ Ingress down · Traefik", "Next: `kuso get events --namespace traefik`"},
		{AlertRulesFailing([]string{"latency"}, 3, "bad query"),
			"@here Alert engine degraded · rules not evaluated: 1 alert rule failed 3 checks in a row and cannot fire: latency. Last error: bad query", "✗ Alert engine degraded · rules not evaluated", ""},
		{PodCrashed(PodCrash{Project: "shop", Service: "web", Env: "production", Pod: "p", Reason: "OOMKilled", Restarts: 4}),
			"@here Crashing · shop/web → production: OOMKilled", "✗ Crashing · shop/web → production", ""},
		{VulnDigest([]VulnGroup{{Image: "minio", Owners: []VulnOwner{addon("a"), addon("b")}, Items: []VulnItem{crit, high}}}),
			"", "⚠ 1 critical, 1 high in the minio image · used by 2 addons", "• CVE-1 (openssl), fixed in 3.1\n• CVE-2 (curl), fixed in 8"},
		{VulnDigest([]VulnGroup{
			{Image: "shop/web", Owners: []VulnOwner{{Kind: "service", Project: "shop", Service: "web"}}, Items: []VulnItem{crit, high}},
			{Image: "minio", Owners: []VulnOwner{addon("a"), addon("b")}, Items: []VulnItem{high}},
		}), "", "⚠ 1 critical, 1 high in 2 images · used by 1 service, 2 addons",
			"• **shop/web**: 1 critical, 1 high. CVE-1 (openssl), fixed in 3.1, and 1 more\n• **minio**: 1 high. CVE-2 (curl), fixed in 8. Used by 2 addons"},
	} {
		tc.e.Timestamp = at
		p := discordPayload(tc.e, mentionFor(tc.e, nil))
		em := embedOf(p)
		push, _ := p["content"].(string)
		desc, _ := em["description"].(string)
		if push != tc.push || em["title"] != tc.title || desc != tc.desc {
			t.Errorf("%s:\n push  %q\n title %q\n desc  %q", tc.e.Type, push, em["title"], desc)
		}
	}
}
