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

// vulnListMax bounds the rows listed on a card; the rest is a count.
const vulnListMax = 5

// VulnGroup is one image with fixable vulnerabilities nobody was told about,
// and everything that runs it.
type VulnGroup struct {
	Image  string // "minio", or project/service for an image a service built
	Owners []VulnOwner
	Items  []VulnItem // criticals first
}

func countVulns(items []VulnItem) string {
	crit := 0
	for _, it := range items {
		if it.Severity == "CRITICAL" {
			crit++
		}
	}
	switch high := len(items) - crit; {
	case crit == 0:
		return strconv.Itoa(high) + " high"
	case high == 0:
		return strconv.Itoa(crit) + " critical"
	default:
		return fmt.Sprintf("%d critical, %d high", crit, high)
	}
}

// usedBy counts what runs the images: "3 services, 17 addons".
func usedBy(groups []VulnGroup) string {
	n := map[string]map[string]bool{}
	for _, g := range groups {
		for _, o := range g.Owners {
			if n[o.Kind] == nil {
				n[o.Kind] = map[string]bool{}
			}
			n[o.Kind][o.label()] = true
		}
	}
	var parts []string
	for _, k := range [][2]string{{"service", "service"}, {"addon", "addon"}, {"platform", "platform component"}} {
		if c := len(n[k[0]]); c > 0 {
			parts = append(parts, Plural(c, k[1]))
		}
	}
	return strings.Join(parts, ", ")
}

// VulnDigest is one card for everything a round of scans found, by image: a
// shared image is one row, not one card per addon running it. It is a
// warning, since nothing is down. groups come worst first.
func VulnDigest(groups []VulnGroup) Event {
	fix := func(it VulnItem) string {
		return fmt.Sprintf("%s (%s), fixed in %s", it.VulnID, it.PkgName, it.FixedVersion)
	}
	var rows []string
	if len(groups) == 1 {
		for _, it := range groups[0].Items {
			rows = append(rows, "• "+fix(it))
		}
	} else {
		for _, g := range groups {
			row := "• **" + g.Image + "**: " + countVulns(g.Items) + ". " + fix(g.Items[0])
			if more := len(g.Items) - 1; more > 0 {
				row += fmt.Sprintf(", and %d more", more)
			}
			if len(g.Owners) > 1 {
				row += ". Used by " + usedBy([]VulnGroup{g})
			}
			rows = append(rows, row)
		}
	}
	if more := len(rows) - vulnListMax; more > 0 {
		rows = append(rows[:vulnListMax], fmt.Sprintf("• …and %d more", more))
	}
	desc := strings.Join(rows, "\n")
	e := Event{
		Type:        EventVulnsFound,
		Description: desc,
		Body:        desc,
		URL:         "/settings/vulnerabilities",
		Severity:    "warn",
		Links:       []EventLink{{Label: "Vulnerabilities", URL: "/settings/vulnerabilities"}},
		// Closes the rows before it (db.closedByOutcome).
		Extra: map[string]string{"digest": "true"},
	}
	if len(groups) == 1 {
		e.Title = "⚠ " + countVulns(groups[0].Items) + " in the " + groups[0].Image + " image · used by " + usedBy(groups)
		if len(groups[0].Owners) == 1 {
			o := groups[0].Owners[0]
			e.Title = "⚠ " + countVulns(groups[0].Items) + " fixable · " + o.label()
			e.URL = o.link()
		}
		return e
	}
	// One vulnerability in several images is still one to fix.
	seen := map[string]bool{}
	var all []VulnItem
	for _, g := range groups {
		for _, it := range g.Items {
			if !seen[it.VulnID] {
				seen[it.VulnID] = true
				all = append(all, it)
			}
		}
	}
	e.Title = "⚠ " + countVulns(all) + " in " + Plural(len(groups), "image") + " · used by " + usedBy(groups)
	return e
}

// VulnsCleared closes the digests: no fixable finding is left.
func VulnsCleared() Event {
	msg := "The latest scans found no vulnerability with a fix that is not applied or ignored."
	return Event{
		Type:        EventVulnsFound,
		Title:       "✓ No fixable vulnerabilities left",
		Description: msg,
		Body:        msg,
		URL:         "/settings/vulnerabilities",
		Severity:    "info",
		Audience:    AudienceFeedOnly,
		Extra:       map[string]string{"digest": "true", "state": "resolved"},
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

// VulnScansWorkAgain closes scan failures.
func VulnScansWorkAgain() Event {
	msg := "The images that could not be scanned have been scanned since, or nothing runs them any more."
	return Event{Type: EventVulnsFound, Title: "✓ Vulnerability scans work again", Description: msg, Body: msg, URL: "/settings/vulnerabilities"}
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
		Extra:       map[string]string{"digest": "true"},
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
		Extra:       map[string]string{"ownerKind": "addon", "addon": addon, "reindex": databases},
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
