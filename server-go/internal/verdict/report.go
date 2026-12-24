package verdict

import (
	"encoding/json"
	"fmt"
	"strings"

	"kuso/server/internal/db"
)

// ReportMarker is in every deploy report comment; the next report edits
// the comment that has it.
const ReportMarker = "<!-- kuso:deploy-report -->"

// ReportRow is one service of a pull request's deploy report.
type ReportRow struct {
	Verdict    db.DeployVerdict
	PreviewURL string
	// ReleaseHook: the environment has one, so it passed before this
	// build went live.
	ReleaseHook bool
	// VulnGate is the build's gate word: passed, failed-open, or "".
	VulnGate string
	Commit   string
}

// ReportBody renders the pull request comment: one section per service.
func ReportBody(pr int, rows []ReportRow) string {
	var b strings.Builder
	b.WriteString(ReportMarker + "\n")
	fmt.Fprintf(&b, "### kuso deploy report · #%d\n", pr)
	for _, r := range rows {
		v := r.Verdict
		fmt.Fprintf(&b, "\n**%s** · %s\n\n| | |\n|---|---|\n", v.Service, stateBadge(v.State))
		if r.PreviewURL != "" {
			fmt.Fprintf(&b, "| Preview | %s |\n", r.PreviewURL)
		}
		if r.Commit != "" {
			fmt.Fprintf(&b, "| Commit | `%s` (build %s) |\n", shortSHA(r.Commit), v.Build)
		} else if v.Build != "" {
			fmt.Fprintf(&b, "| Build | %s |\n", v.Build)
		}
		if r.ReleaseHook {
			b.WriteString("| Migration | release hook passed |\n")
		}
		switch r.VulnGate {
		case "passed":
			b.WriteString("| Vulnerabilities | gate passed |\n")
		case "failed-open":
			b.WriteString("| Vulnerabilities | not scanned (the gate let it through) |\n")
		}
		fmt.Fprintf(&b, "| Deploy check | %s |\n", cell(verdictLine(v)))
		var sig Signals
		if json.Unmarshal(v.Signals, &sig) == nil && v.State != StateWatching {
			if len(sig.NewErrors) == 0 {
				b.WriteString("| New errors | none |\n")
			} else {
				var parts []string
				for i, g := range sig.NewErrors {
					if i == 3 {
						parts = append(parts, fmt.Sprintf("and %d more", len(sig.NewErrors)-3))
						break
					}
					parts = append(parts, fmt.Sprintf("%dx `%s`", g.Count, cell(clip(g.Message, 80))))
				}
				fmt.Fprintf(&b, "| New errors | %s |\n", strings.Join(parts, "; "))
			}
			if sig.Current.P95Ms > 0 {
				p := fmt.Sprintf("%d ms", sig.Current.P95Ms)
				if sig.Baseline.P95Ms > 0 && sig.Baseline.Requests >= minRequests {
					p += fmt.Sprintf(" (%+d ms against the version before)", sig.Current.P95Ms-sig.Baseline.P95Ms)
				}
				fmt.Fprintf(&b, "| p95 latency | %s |\n", p)
			}
		}
	}
	b.WriteString("\n<sub>Updated by kuso on every deploy of this pull request.</sub>\n")
	return b.String()
}

func verdictLine(v db.DeployVerdict) string {
	if v.State == StateWatching {
		return "watching the new version until " + v.WindowEndsAt.UTC().Format("15:04:05 UTC")
	}
	s := v.Summary
	if v.Guard == GuardReverted {
		s += "; " + v.GuardDetail
	}
	return s
}

func stateBadge(state string) string {
	switch state {
	case StateHealthy:
		return "✅ healthy"
	case StateRegressed:
		return "❌ regressed"
	case StateInconclusive:
		return "⚪ not verified"
	}
	return "⏳ checking"
}

// NodeRestarted reports whether a server restart kept v from being judged.
func NodeRestarted(v db.DeployVerdict) bool {
	var sig Signals
	return json.Unmarshal(v.Signals, &sig) == nil && sig.NodeRestarted
}

// CommitState is the commit status a verdict posts.
func CommitState(state string) string {
	switch state {
	case StateRegressed, StateBaseline:
		return "failure"
	case StateWatching:
		return "pending"
	}
	return "success"
}

func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("|", "\\|", "`", "'").Replace(s)
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
