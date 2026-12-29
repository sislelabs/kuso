package builds

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// fakeDeleter records what the sweep tried to untag. digests optionally
// maps "repo:tag" → manifest digest so tests can model tags that share
// one manifest (the digest-vs-tag protection); a tag absent from the
// map resolves to "" (tag doesn't exist), which is a valid registry
// answer and never an error.
type fakeDeleter struct {
	deleted []string
	digests map[string]string
}

func (f *fakeDeleter) DeleteImageTag(_ context.Context, repo, tag string) error {
	f.deleted = append(f.deleted, repo+":"+tag)
	return nil
}

func (f *fakeDeleter) ResolveTagDigest(_ context.Context, repo, tag string) (string, error) {
	return f.digests[repo+":"+tag], nil
}

// TestSweepImagesPastWindow_ProtectsPinnedCronImages covers the case the
// protection exists FOR. A pinned cron (pinImage=true) is deliberately
// skipped by promoteToCrons, so it keeps referencing an older tag than
// any live env and falls out of the newest-N window sooner than
// anything else on the cluster — it is the single most likely thing to
// be swept.
//
// The KusoCronSpec.PinImage doc comment promises pinning is safe
// *because* the sweep treats cron-referenced images as in-use. This
// test is what makes that promise true rather than assumed.
func TestSweepImagesPastWindow_ProtectsPinnedCronImages(t *testing.T) {
	t.Parallel()
	seedB := func(name, tag string, sec int64) seed {
		return typedSeed(kube.GVRBuilds, "KusoBuild", &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso",
				CreationTimestamp: metav1.NewTime(time.Unix(sec, 0)),
				Labels:            map[string]string{"kuso.sislelabs.com/build-state": "done"},
				Annotations:       map[string]string{annPhase: "succeeded"},
			},
			Spec: kube.KusoBuildSpec{
				Project: "alpha", Service: "alpha-web",
				Image: &kube.KusoImage{Repository: "reg.local:5000/alpha/web", Tag: tag},
			},
		})
	}

	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		// Pinned: promoteToCrons skips it, so it stays on the ancient tag.
		typedSeed(kube.GVRCrons, "KusoCron", &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-pinned", Namespace: "kuso"},
			Spec: kube.KusoCronSpec{
				Project: "alpha", Service: "alpha-web", Kind: "service", PinImage: true,
				Image: &kube.KusoImage{Repository: "reg.local:5000/alpha/web", Tag: "ancient0000"},
			},
		}),
		seedB("alpha-web-ancient", "ancient0000", 100),
		seedB("alpha-web-mid", "midtag00000", 500),
		seedB("alpha-web-new", "newtag11111", 900),
	)

	del := &fakeDeleter{}
	// keep=1 → both older builds are outside the window; only the
	// pinned cron's tag must survive.
	if _, err := SweepImagesPastWindow(context.Background(), s.Kube, "kuso", nil, del, 1, nil); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	for _, d := range del.deleted {
		if d == "alpha/web:ancient0000" {
			t.Fatalf("sweep untagged a PINNED cron's image (%s) — pinImage would rot into ImagePullBackOff, "+
				"breaking the guarantee KusoCronSpec.PinImage documents", d)
		}
	}
	// Sanity: the sweep must still be doing its job on unreferenced tags,
	// otherwise this test would pass on a no-op sweep.
	var sweptMid bool
	for _, d := range del.deleted {
		if d == "alpha/web:midtag00000" {
			sweptMid = true
		}
	}
	if !sweptMid {
		t.Errorf("sweep did not untag the unreferenced mid tag; deleted=%v — test would pass vacuously", del.deleted)
	}
}
