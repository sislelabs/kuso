package notify

import (
	"fmt"
	"strconv"
	"strings"
)

// VulnOwner names what runs a scanned image: a service, an addon, or a
// platform workload (Namespace/Workload).
type VulnOwner struct {
	Kind      string // service | addon | platform
	Project   string
	Service   string
	Addon     string
	Namespace string
	Workload  string
}

func (o VulnOwner) label() string {
	switch o.Kind {
	case "service":
		return Scope(o.Project, o.Service, "")
	case "addon":
		return Scope(o.Project, o.Addon+" (addon)", "")
	}
	return "platform · " + o.Namespace + "/" + o.Workload
}

func (o VulnOwner) link() string {
	switch o.Kind {
	case "service":
		return ServiceLink(o.Project, o.Service, "vulnerabilities", "")
	case "addon":
		return projectURL(o.Project)
	}
	return "/settings/vulnerabilities"
}

// VulnItem is one finding in a vulnerabilities_found event.
type VulnItem struct {
	VulnID, Severity, PkgName, InstalledVersion, FixedVersion string
}

// vulnListMax bounds the findings listed on a card; the rest is a count.
const vulnListMax = 5

// VulnerabilitiesFound: a scan found fixable critical/high CVEs this
// owner hasn't been told about. Error severity when any is critical.
func VulnerabilitiesFound(o VulnOwner, items []VulnItem) Event {
	crit := 0
	for _, it := range items {
		if it.Severity == "CRITICAL" {
			crit++
		}
	}
	sev := "warn"
	if crit > 0 {
		sev = "error"
	}
	var b strings.Builder
	for i, it := range items {
		if i == vulnListMax {
			fmt.Fprintf(&b, "• …and %d more\n", len(items)-vulnListMax)
			break
		}
		fmt.Fprintf(&b, "• %s %s · %s %s → %s\n", it.Severity, it.VulnID, it.PkgName, it.InstalledVersion, it.FixedVersion)
	}
	noun := "vulnerabilities"
	if len(items) == 1 {
		noun = "vulnerability"
	}
	return Event{
		Type:        EventVulnsFound,
		Title:       fmt.Sprintf("⚠ %d new fixable %s · %s", len(items), noun, o.label()),
		Description: strings.TrimRight(b.String(), "\n"),
		Body:        strings.TrimRight(b.String(), "\n"),
		Project:     o.Project,
		Service:     o.Service,
		URL:         o.link(),
		Severity:    sev,
		Fields: []EventField{
			{Name: "Critical", Value: strconv.Itoa(crit) + " critical", Inline: true},
			{Name: "High", Value: strconv.Itoa(len(items)-crit) + " high", Inline: true},
		},
		Extra: map[string]string{"ownerKind": o.Kind, "addon": o.Addon, "namespace": o.Namespace, "workload": o.Workload},
	}
}

// VulnScanFailed: a nightly or manual scan failed. The image's state is
// unknown, not clean.
func VulnScanFailed(o VulnOwner, imageRef, msg string) Event {
	return Event{
		Type:        EventScanFailed,
		Title:       "⚠ Vulnerability scan failed · " + o.label(),
		Description: msg,
		Body:        msg,
		Project:     o.Project,
		Service:     o.Service,
		URL:         o.link(),
		Severity:    "warn",
		Fields:      []EventField{{Name: "Image", Value: "`" + imageRef + "`"}},
	}
}

// VulnScanOverdue: nightly scanning as a whole has stopped.
func VulnScanOverdue(msg string) Event {
	return Event{
		Type:        EventScanFailed,
		Title:       "⚠ Vulnerability scanning has stopped",
		Description: msg,
		Body:        msg,
		URL:         "/settings/vulnerabilities",
		Severity:    "warn",
	}
}

// VulnBaselineComplete summarises the first-ever sweep, whose findings
// are recorded as known instead of alerted owner by owner.
func VulnBaselineComplete(images, withFixableCritical int) Event {
	sev := "info"
	if withFixableCritical > 0 {
		sev = "warn"
	}
	msg := fmt.Sprintf("Baseline vulnerability scan complete: %d images, %d with fixable criticals — see Settings → Vulnerability scanning",
		images, withFixableCritical)
	return Event{
		Type:        EventVulnsFound,
		Title:       "Baseline vulnerability scan complete",
		Description: msg,
		Body:        msg,
		URL:         "/settings/vulnerabilities",
		Severity:    sev,
	}
}

// AddonImageUpdated: an addon was moved onto a newer image of the same
// tag. fixedBefore/fixedAfter are fixable critical+high counts.
func AddonImageUpdated(project, addon, image, digest string, fixedBefore, fixedAfter int, manual bool) Event {
	o := VulnOwner{Kind: "addon", Project: project, Addon: addon}
	how := "automatically"
	if manual {
		how = "on request"
	}
	msg := fmt.Sprintf("Rolling onto the newest `%s` image %s. Fixable critical+high: %d → %d.", image, how, fixedBefore, fixedAfter)
	if fixedBefore < 0 {
		msg = fmt.Sprintf("Rolling onto the newest `%s` image %s.", image, how)
	}
	return Event{
		Type:        EventAddonImageUpdated,
		Title:       "Addon image updated · " + o.label(),
		Description: msg,
		Body:        msg,
		Project:     project,
		URL:         o.link(),
		Severity:    "info",
		Fields:      []EventField{{Name: "Image", Value: "`" + image + "@" + digest + "`"}},
		Extra:       map[string]string{"ownerKind": "addon", "addon": addon},
	}
}

// AddonCollationChanged: the postgres image an addon now runs sorts text
// differently from the one its indexes were built with.
func AddonCollationChanged(project, addon, databases string) Event {
	o := VulnOwner{Kind: "addon", Project: project, Addon: addon}
	msg := "The image's text sort order changed under existing indexes: " + databases +
		". Until they are rebuilt, lookups on text can miss rows. In each database run: REINDEX DATABASE CONCURRENTLY <name>; ALTER DATABASE <name> REFRESH COLLATION VERSION;"
	return Event{
		Type:        EventAddonImageUpdated,
		Title:       "⚠ Postgres indexes need a rebuild · " + o.label(),
		Description: msg,
		Body:        msg,
		Project:     project,
		URL:         o.link(),
		Severity:    "warn",
		Extra:       map[string]string{"ownerKind": "addon", "addon": addon},
	}
}

// AddonImageRolledBack: an image update never got Ready and the addon
// was pinned back to the image it ran before.
func AddonImageRolledBack(project, addon, image, failedDigest, msg string) Event {
	o := VulnOwner{Kind: "addon", Project: project, Addon: addon}
	return Event{
		Type:        EventAddonImageUpdated,
		Title:       "⚠ Addon image update rolled back · " + o.label(),
		Description: msg,
		Body:        msg,
		Project:     project,
		URL:         o.link(),
		Severity:    "warn",
		Fields:      []EventField{{Name: "Image", Value: "`" + image + "@" + failedDigest + "`"}},
		Extra:       map[string]string{"ownerKind": "addon", "addon": addon},
	}
}
