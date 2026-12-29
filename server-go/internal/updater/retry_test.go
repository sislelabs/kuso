package updater

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The server rolls before the activator and operator, so after those fail or
// the Job dies the server is on latest while the update isn't finished.
func TestStartUpdate_LatestCanBeRetriedOnlyWhenUnfinished(t *testing.T) {
	for phase, want := range map[string]bool{
		"": false, "done": false, "failed": true, "rolled-back": true, "rollback-failed": true,
	} {
		s, cs := pinnedService(t, "v0.58.1", "v0.58.1")
		// A breaking release blocks a first install, not finishing it.
		s.state = State{LastChecked: time.Now(), Current: "v0.58.1", Latest: "v0.58.1", CanAutoUpgrade: false, BlockedReason: "breaking"}
		if phase != "" {
			if _, err := cs.CoreV1().ConfigMaps("kuso").Create(context.Background(), statusCM(phase), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		job, err := s.StartUpdateWith(context.Background(), "", UpdateOptions{})
		if (err == nil) != want {
			t.Errorf("last update %q: started=%v err=%v, want started=%v", phase, err == nil, err, want)
			continue
		}
		if !want {
			if !strings.Contains(err.Error(), "already on latest") {
				t.Errorf("last update %q: %v", phase, err)
			}
			continue
		}
		if env := jobEnv(createdJob(t, cs, job)); env["KUSO_TARGET_VERSION"] != "v0.58.1" || env["KUSO_SKIP_CRDS"] != "" {
			t.Errorf("last update %q: job env %v", phase, env)
		}
	}
}

// A run killed after `set image` leaves the target in the Deployment; the next
// run, for the same version or a later one, must still know what to go back to.
func TestEntrypointPriorImageSurvivesInterruptedRoll(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	fns := entrypointFunc(t, "prior_image") + "\n" + entrypointFunc(t, "set_prior_image") + "\n"
	const stub = `set -euo pipefail
NS=kuso PRIOR_CM=cm STORE=$(mktemp); echo '{}' > "$STORE"
trap 'rm -f "$STORE"' EXIT
kubectl() {
  case "$1" in
    create) return 1 ;;
    rollout) [ -n "${UP:-}" ] ;;
    get) for a in "$@"; do case "$a" in jsonpath=*) a="${a#jsonpath=\{}"; jq -r "${a%\}} // empty" "$STORE" ;; esac; done ;;
    patch) while [ "$1" != -p ]; do shift; done; jq --argjson p "$2" '. * $p | .data |= with_entries(select(.value != null))' "$STORE" > "$STORE.n"; mv "$STORE.n" "$STORE" ;;
  esac
}
`
	got := runBash(t, stub+fns+`
p() { prior_image "$@" kuso kuso-server; }
echo "first $(p server v1 v2)"
echo "retry $(p server v2 v2)"
echo "other $(p operator v2 v2)"
echo "newer $(p server v2 v3)"
echo "newer-retry $(p server v3 v3)"
echo "came-up-after-all $(UP=1; p server v2 v3)"
set_prior_image server null
echo "after-success $(p server v3 v3)"
`)
	if want := "first v1\nretry v1\nother v2\nnewer v1\nnewer-retry v1\ncame-up-after-all v2\nafter-success v3"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
