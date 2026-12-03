package version

import (
	"regexp"
	"strings"
)

var releaseTagRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// IsReleaseBuild reports whether this binary was built by the release flow
// (or install-cli.sh's source fallback), which stamp the tag via ldflags.
// A bare `go build` reports the embedded CLI_VERSION but is a dev build:
// replacing it with a download would throw away someone's local changes.
func IsReleaseBuild() bool {
	return releaseTagRE.MatchString(strings.TrimSpace(ldflagsVersion))
}

// LatestRelease returns the tag of the newest GitHub release; tests swap it.
var LatestRelease = latestVersionFromGit
