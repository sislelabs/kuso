package kube

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestLabelValueOf(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, v := range []string{"", "1.2.3", "_nightly", "nightly", "v1.2.3-", "v1.2.3", "___", "1.27@sha256:" + strings.Repeat("a", 64),
		"build-" + strings.Repeat("a", 64), "build-" + strings.Repeat("a", 65)} {
		got := LabelValueOf(v)
		if errs := validation.IsValidLabelValue(got); len(errs) > 0 {
			t.Errorf("LabelValueOf(%q) = %q: %v", v, got, errs)
		}
		if len(validation.IsValidLabelValue(v)) == 0 && got != v {
			t.Errorf("LabelValueOf(%q) changed a valid value to %q", v, got)
		}
		if was, dup := seen[got]; dup {
			t.Errorf("%q and %q share the label %q", was, v, got)
		}
		seen[got] = v
	}
}
