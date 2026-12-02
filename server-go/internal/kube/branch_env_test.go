package kube

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestBranchSlug(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"agent/fix-login":  "agent-fix-login",
		"Agent/Fix_Login!": "agent-fix-login",
		"claude/x":         "claude-x",
	}
	for in, want := range cases {
		if got := BranchSlug(in); got != want {
			t.Errorf("BranchSlug(%q) = %q, want %q", in, got, want)
		}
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
