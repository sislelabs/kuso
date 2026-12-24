package kube

import (
	"regexp"
	"strings"
	"testing"
)

// JetStream's own limit has to follow the disk, or a bigger disk holds no
// more. The pod carries the limit so that a change restarts it.
func TestNATSStoreLimitFollowsDisk(t *testing.T) {
	t.Parallel()
	conf := regexp.MustCompile(`max_file_store: (\S+)`)
	pod := regexp.MustCompile(`nats-store-limit: "(\d+)"`)
	for size, want := range map[string]string{
		"":      "4831838208", // 5Gi
		"100Gi": "96636764160",
		"1.5Ti": "1484340697497",
		"50G":   "45000000000",
		"1Gi":   "1073741824", // no less than it was
		"500Mi": "524288000",  // nor more than the disk
	} {
		for _, ha := range []string{"false", "true"} {
			out := helmTemplateAddon(t, "nats", "ha="+ha, "storageSize="+size)
			c, p := conf.FindStringSubmatch(out), pod.FindStringSubmatch(out)
			if c == nil || p == nil || c[1] != want || p[1] != want {
				t.Errorf("storageSize=%q ha=%s: config %v, pod %v, want %s", size, ha, c, p, want)
			}
		}
	}
}

// Two mailpits can't share the one ReadWriteOnce disk.
func TestMailpitStopsBeforeItsReplacementStarts(t *testing.T) {
	t.Parallel()
	if out := helmTemplateAddon(t, "mailpit"); !strings.Contains(out, "type: Recreate") {
		t.Error("mailpit rolls with two pods on one disk")
	}
}
