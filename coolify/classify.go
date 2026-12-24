// Resource classifier. Each Coolify resource (Application, Service,
// Database) is mapped to a Verdict that decides whether the
// migration tool will create a kuso CR for it, skip it (with a
// reason), or flag it for human review.

package coolify

import (
	"regexp"
	"strings"
)

// pgExtensionRE matches Postgres images that bundle an extension.
var pgExtensionRE = regexp.MustCompile(`pgvector|timescaledb|postgis|supabase|paradedb`)

// digestTagRE matches the digest Coolify keeps in the tag field.
var digestTagRE = regexp.MustCompile(`^(sha256[-:])?[0-9a-f]{64}$`)

type Kind string

const (
	// KindCoolifyApp = nixpacks/dockerfile/static. Auto-convertible
	// to a KusoService.
	KindCoolifyApp Kind = "coolify-app"
	// KindComposeSkip = build_pack=dockercompose. User asked to skip
	// these entirely. We still surface them in the report so the
	// operator knows what wasn't migrated.
	KindComposeSkip Kind = "compose-skip"
	// KindCoolifyService = Coolify "service stack" (one-click
	// postgres+pgadmin etc.). Always docker-compose under the hood,
	// so also skip.
	KindCoolifyService Kind = "service-stack-skip"
	// KindDatabase = standalone DB. Maps to KusoAddon.
	KindDatabase Kind = "database"
)

// Verdict is the result of classifying one resource.
type Verdict struct {
	Kind   Kind   `json:"kind"`
	Action string `json:"action"` // "migrate" | "skip" | "flag"
	Reason string `json:"reason"` // human-readable for the report
}

func ClassifyApplication(a Application) Verdict {
	flag := func(why string) Verdict { return Verdict{Kind: KindCoolifyApp, Action: "flag", Reason: why} }
	switch strings.ToLower(a.BuildPack) {
	case "nixpacks", "dockerfile", "static":
		if strings.TrimSpace(a.Dockerfile) != "" {
			return flag("built from a Dockerfile pasted into Coolify, and kuso builds from a git repo — commit it to one, then `kuso service add --runtime dockerfile --repo …`")
		}
		if !a.HasRepo() {
			return flag("no git repo of its own (Coolify's placeholder is " + placeholderRepo + ") — put its source in a repo, then `kuso service add --repo …`")
		}
		return Verdict{Kind: KindCoolifyApp, Action: "migrate",
			Reason: "git-backed " + a.BuildPack + " app — direct port to KusoService"}
	case "dockerimage":
		if strings.TrimSpace(a.DockerRegistryImageName) == "" {
			return flag("image app without an image name — review manually")
		}
		if digestTagRE.MatchString(a.DockerRegistryImageTag) || strings.Contains(a.DockerRegistryImageName, "@") {
			return flag("pinned to an image digest, and kuso runs repository:tag — pick a tag, then `kuso service add --runtime image --image-repo … --image-tag …`")
		}
		return Verdict{Kind: KindCoolifyApp, Action: "migrate",
			Reason: "prebuilt image app — KusoService runtime=image"}
	case "dockercompose":
		return Verdict{Kind: KindComposeSkip, Action: "skip",
			Reason: "docker-compose stacks are skipped per migration policy — kuso doesn't run compose; rewrite as N services or keep on Coolify"}
	default:
		return Verdict{Kind: KindCoolifyApp, Action: "flag",
			Reason: "unknown build_pack=" + a.BuildPack + " — review manually"}
	}
}

// ClassifyService — every Coolify "service stack" is skipped because
// they're docker-compose under the hood.
func ClassifyService(_ Service) Verdict {
	return Verdict{Kind: KindCoolifyService, Action: "skip",
		Reason: "Coolify service stack (docker-compose) — skip per migration policy"}
}

// ClassifyDatabase maps Coolify's "standalone-<engine>" labels to
// kuso addon kinds. Returns flag (not migrate) when the engine isn't
// supported by kuso addons today.
func ClassifyDatabase(d Database) Verdict {
	short := strings.TrimPrefix(strings.ToLower(d.DatabaseType), "standalone-")
	switch short {
	case "postgresql", "postgres":
		if m := pgExtensionRE.FindString(strings.ToLower(d.Image)); m != "" {
			return Verdict{Kind: KindDatabase, Action: "flag", Reason: "its image bundles " + m + ", and the kuso addon runs stock postgres — if the app needs the extension, run the image as a service; if not, `kuso project addon add … postgres`"}
		}
		return Verdict{Kind: KindDatabase, Action: "migrate", Reason: "postgres → KusoAddon kind=postgres"}
	case "redis":
		return Verdict{Kind: KindDatabase, Action: "migrate", Reason: "redis → KusoAddon kind=redis"}
	case "mongodb":
		return Verdict{Kind: KindDatabase, Action: "migrate", Reason: "mongodb → KusoAddon kind=mongodb"}
	case "mysql":
		return Verdict{Kind: KindDatabase, Action: "migrate", Reason: "mysql → KusoAddon kind=mysql"}
	case "clickhouse":
		return Verdict{Kind: KindDatabase, Action: "migrate", Reason: "clickhouse → KusoAddon kind=clickhouse"}
	case "mariadb":
		return Verdict{Kind: KindDatabase, Action: "flag", Reason: "mariadb has no kuso addon — the closest is kind=mysql; verify dump/restore compatibility, then create it by hand"}
	case "dragonfly", "keydb":
		return Verdict{Kind: KindDatabase, Action: "flag", Reason: short + " has no kuso addon — redis or valkey are the closest; manual migration"}
	default:
		return Verdict{Kind: KindDatabase, Action: "flag", Reason: "unknown database_type=" + d.DatabaseType + " — review manually"}
	}
}

// AddonKindFromCoolify maps a Coolify standalone-* type onto a kuso
// addon kind, returning empty when no mapping exists.
func AddonKindFromCoolify(coolifyType string) string {
	short := strings.TrimPrefix(strings.ToLower(coolifyType), "standalone-")
	switch short {
	case "postgres", "postgresql":
		return "postgres"
	case "redis":
		return "redis"
	case "mongodb":
		return "mongodb"
	case "mysql":
		return "mysql"
	case "clickhouse":
		return "clickhouse"
	}
	return ""
}
