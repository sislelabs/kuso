package kube

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
)

// Branch environments are previews made from a branch push instead of a
// pull request (KusoPreviewsSpec.BranchEnvs). They share the preview
// machinery and differ only in naming:
//
//	PR #7:              CR <fqn>-pr-7,       scope preview-pr-7,       host <svc>-pr-7.<base>
//	branch agent/login: CR <fqn>-br-<slug>,  scope preview-br-<slug>,  host <svc>-<slug>.<base>
const (
	BranchEnvScopePrefix = "preview-br-"
	// LabelPreviewBranch marks a branch env's addon clones with its slug,
	// the counterpart of kuso.sislelabs.com/preview-pr.
	LabelPreviewBranch = LabelPrefix + "preview-branch"
	// AnnLastPushAt is when a preview or branch env last got a push
	// (RFC 3339). Idle reclaim counts from it.
	AnnLastPushAt = LabelPrefix + "last-push-at"
	// AnnReclaimWarnedAt is when the idle-reclaim warning went out for the
	// current idle stretch. A push clears it.
	AnnReclaimWarnedAt = LabelPrefix + "reclaim-warned-at"
)

const (
	DefaultBranchEnvTTL     = 72 * time.Hour
	DefaultBranchEnvMax     = 10
	DefaultReclaimAfterDays = 7
	// branchSlugMax keeps <fqn>-br-<slug> inside helm's 53-character
	// release names for ordinary project and service names.
	branchSlugMax = 24
)

var slugUnsafeRE = regexp.MustCompile(`[^a-z0-9]+`)

// BranchSlug is the DNS-safe name a branch's environment is known by. A
// branch that is a slug already keeps its name ("fix-login"); any other gets
// a hash of the full branch ("agent/Fix-Login" → "agent-fix-login-1a2b3c"),
// so "agent/fix-login", "agent-fix-login" and "Agent/Fix_Login" never share
// one environment. Long names are cut before the hash.
func BranchSlug(branch string) string {
	s := branchSlugBase(branch)
	if s == branch && len(s) <= branchSlugMax && s != "" {
		return s
	}
	return hashedSlug(s, branch)
}

// LegacyBranchSlug is the slug envs made before BranchSlug hashed every
// changed name were given: a hash only past branchSlugMax. Their envs keep it
// while their own branch is pushed.
func LegacyBranchSlug(branch string) string {
	s := branchSlugBase(branch)
	if len(s) <= branchSlugMax && s != "" {
		return s
	}
	return hashedSlug(s, branch)
}

func branchSlugBase(branch string) string {
	return strings.Trim(slugUnsafeRE.ReplaceAllString(strings.ToLower(branch), "-"), "-")
}

func hashedSlug(s, branch string) string {
	sum := sha256.Sum256([]byte(branch))
	head := strings.TrimRight(s[:min(len(s), branchSlugMax-7)], "-")
	if head == "" {
		return "b-" + hex.EncodeToString(sum[:])[:6]
	}
	return head + "-" + hex.EncodeToString(sum[:])[:6]
}

// BranchEnvMatches reports whether branch matches a branchEnvs pattern.
// "*" matches any run of characters, "/" included, so "agent/*" covers
// "agent/a/b"; everything else is literal.
func BranchEnvMatches(pattern, branch string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || branch == "" {
		return false
	}
	var b strings.Builder
	b.WriteString("^")
	for i, part := range strings.Split(pattern, "*") {
		if i > 0 {
			b.WriteString(".*")
		}
		b.WriteString(regexp.QuoteMeta(part))
	}
	b.WriteString("$")
	ok, err := regexp.MatchString(b.String(), branch)
	return err == nil && ok
}

// PreviewScopeSuffix maps a preview's env scope label to the suffix its
// CR, Service and per-env Secret are named with: "preview-pr-7" → "pr-7",
// "preview-br-x" → "br-x".
func PreviewScopeSuffix(scope string) (string, bool) {
	if n, ok := strings.CutPrefix(scope, "preview-pr-"); ok && n != "" {
		return "pr-" + n, true
	}
	if s, ok := strings.CutPrefix(scope, BranchEnvScopePrefix); ok && s != "" {
		return "br-" + s, true
	}
	return "", false
}

// IsBranchEnv reports whether e is a branch environment.
func IsBranchEnv(e *KusoEnvironment) bool {
	return e != nil && e.Spec.Kind == "preview" && e.Spec.PullRequest == nil &&
		strings.HasPrefix(e.Labels[LabelEnv], BranchEnvScopePrefix)
}

// BranchEnvTTL is how long a branch env lives after its last push.
func (b *KusoBranchEnvsSpec) BranchEnvTTL() time.Duration {
	if b == nil || strings.TrimSpace(b.TTL) == "" {
		return DefaultBranchEnvTTL
	}
	d, err := time.ParseDuration(strings.TrimSpace(b.TTL))
	if err != nil || d <= 0 {
		return DefaultBranchEnvTTL
	}
	return d
}

// Limit is the most branch envs a project may run at once.
func (b *KusoBranchEnvsSpec) Limit() int {
	if b == nil || b.Max <= 0 {
		return DefaultBranchEnvMax
	}
	return b.Max
}

// ReclaimDays is how many days without a push a preview or branch env
// keeps running. Unset means DefaultReclaimAfterDays, 0 means never.
func (p *KusoPreviewsSpec) ReclaimDays() int {
	if p == nil || p.ReclaimAfterDays == nil {
		return DefaultReclaimAfterDays
	}
	return max(*p.ReclaimAfterDays, 0)
}

// BranchEnvsOn reports whether the project gives matching branches their
// own environment.
func (p *KusoPreviewsSpec) BranchEnvsOn() bool {
	return p != nil && p.BranchEnvs != nil && strings.TrimSpace(p.BranchEnvs.Pattern) != ""
}
