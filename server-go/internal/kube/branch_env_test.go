package kube

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestBranchSlug(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"agent-fix-login", "main", "feat-a"} {
		if got := BranchSlug(in); got != in {
			t.Errorf("BranchSlug(%q) = %q, want the branch itself", in, got)
		}
	}
	for in, prefix := range map[string]string{"agent/fix-login": "agent-fix-login-", "Agent/Fix_Login!": "agent-fix-login-", "claude/x": "claude-x-"} {
		if got := BranchSlug(in); !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+6 {
			t.Errorf("BranchSlug(%q) = %q, want %s<hash>", in, got, prefix)
		}
	}
	// D7-1: branches that slug alike get environments of their own.
	for _, set := range [][]string{
		{"agent/fix-login", "agent-fix-login", "agent/Fix_Login", "Agent/fix-login"},
		{"feat/a", "feat-a"},
	} {
		seen := map[string]string{}
		for _, b := range set {
			s := BranchSlug(b)
			if other, ok := seen[s]; ok {
				t.Errorf("%q and %q share slug %q", b, other, s)
			}
			seen[s] = b
		}
	}
	if got := LegacyBranchSlug("agent/fix-login"); got != "agent-fix-login" {
		t.Errorf("LegacyBranchSlug = %q, want the old unhashed slug", got)
	}
	long1 := BranchSlug("agent/" + strings.Repeat("a", 60) + "-one")
	long2 := BranchSlug("agent/" + strings.Repeat("a", 60) + "-two")
	if long1 == long2 {
		t.Errorf("two long branches share slug %q", long1)
	}
	for _, s := range []string{long1, BranchSlug("///"), BranchSlug("agent/" + strings.Repeat("ü", 40))} {
		if len(s) > branchSlugMax || len(validation.IsDNS1123Label(s)) > 0 {
			t.Errorf("slug %q is not a short DNS label", s)
		}
		if errs := validation.IsValidLabelValue(BranchEnvScopePrefix + s); len(errs) > 0 {
			t.Errorf("scope label for %q invalid: %v", s, errs)
		}
	}
}

func TestBranchEnvMatches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pattern, branch string
		want            bool
	}{
		{"agent/*", "agent/fix", true},
		{"agent/*", "agent/a/b", true},
		{"agent/*", "agents/fix", false},
		{"agent/*", "main", false},
		{"*", "anything", true},
		{"release.x", "releaseAx", false},
		{"", "agent/fix", false},
	}
	for _, c := range cases {
		if got := BranchEnvMatches(c.pattern, c.branch); got != c.want {
			t.Errorf("BranchEnvMatches(%q, %q) = %v", c.pattern, c.branch, got)
		}
	}
}

func TestPreviewScopeSuffix(t *testing.T) {
	t.Parallel()
	for scope, want := range map[string]string{"preview-pr-7": "pr-7", "preview-br-agent-x": "br-agent-x", "staging": "", "preview-pr-": ""} {
		got, ok := PreviewScopeSuffix(scope)
		if got != want || ok != (want != "") {
			t.Errorf("PreviewScopeSuffix(%q) = %q, %v", scope, got, ok)
		}
	}
	if got := EnvScopeSecretName("p", "api", "preview-br-agent-x"); got != "p-api-br-agent-x-secrets" {
		t.Errorf("EnvScopeSecretName = %q", got)
	}
}

func TestReclaimDays(t *testing.T) {
	t.Parallel()
	zero, ten := 0, 10
	var nilSpec *KusoPreviewsSpec
	if nilSpec.ReclaimDays() != DefaultReclaimAfterDays || (&KusoPreviewsSpec{}).ReclaimDays() != DefaultReclaimAfterDays {
		t.Error("unset reclaim is not the default")
	}
	if (&KusoPreviewsSpec{ReclaimAfterDays: &zero}).ReclaimDays() != 0 || (&KusoPreviewsSpec{ReclaimAfterDays: &ten}).ReclaimDays() != 10 {
		t.Error("explicit reclaim days not honoured")
	}
}
