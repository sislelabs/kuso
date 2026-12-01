package builds

import (
	"context"
	"errors"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// waitingProject is one project's share of the build queue: a FIFO per
// service, the service whose head waits longest first.
type waitingProject struct {
	project  string
	services [][]*kube.KusoBuild
	// served is when the project last started a build.
	served time.Time
}

// order is the sequence the project's builds start in: each service in turn.
func (w *waitingProject) order() []*kube.KusoBuild {
	var out []*kube.KusoBuild
	for round := 0; ; round++ {
		n := len(out)
		for _, q := range w.services {
			if round < len(q) {
				out = append(out, q[round])
			}
		}
		if len(out) == n {
			return out
		}
	}
}

// waitingProjects returns the projects with builds to dispatch, the one that
// started a build longest ago first. Between projects that never did, and
// within a project, the older build goes first. It is read off the build CRs,
// so a restart or a new leader keeps everyone's place. A namespace that
// can't be listed is left out and reported in err.
func (s *Service) waitingProjects(ctx context.Context, namespaces []string) ([]waitingProject, error) {
	var errs []error
	type svcKey struct{ ns, project, service string }
	queues := map[svcKey][]*kube.KusoBuild{}
	for _, ns := range namespaces {
		raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{LabelBuildState: "queued"})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for i := range raw {
			b := &raw[i]
			if ciGateHolds(b) {
				continue // evaluateCIGates releases it
			}
			k := svcKey{ns, b.Spec.Project, b.Spec.Service}
			queues[k] = append(queues[k], b)
		}
	}
	if len(queues) == 0 {
		return nil, errors.Join(errs...)
	}
	byProject := map[string]*waitingProject{}
	nsOf := map[string]string{}
	for k, q := range queues {
		sort.SliceStable(q, func(i, j int) bool { return queuedBefore(q[i], q[j]) })
		w := byProject[k.project]
		if w == nil {
			w = &waitingProject{project: k.project}
			byProject[k.project] = w
			nsOf[k.project] = k.ns
		}
		w.services = append(w.services, q)
	}
	out := make([]waitingProject, 0, len(byProject))
	for _, w := range byProject {
		sort.SliceStable(w.services, func(i, j int) bool { return queuedBefore(w.services[i][0], w.services[j][0]) })
		w.served = s.lastBuildStart(ctx, nsOf[w.project], w.project)
		out = append(out, *w)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].served.Equal(out[j].served) {
			return out[i].served.Before(out[j].served)
		}
		return queuedBefore(out[i].services[0][0], out[j].services[0][0])
	})
	return out, errors.Join(errs...)
}

// lastBuildStart is when the project last took a build slot.
func (s *Service) lastBuildStart(ctx context.Context, ns, project string) time.Time {
	var last time.Time
	for _, u := range s.listBuildsForAdmission(ctx, ns, project, LabelBuildState+"!=queued") {
		at := u.GetCreationTimestamp().Time
		if t, err := time.Parse(time.RFC3339, u.GetAnnotations()[annDispatchedAt]); err == nil {
			at = t
		}
		if at.After(last) {
			last = at
		}
	}
	return last
}

// countDispatchableLocked counts the services whose next queued build only
// waits for a slot: not for CI, its service's running build or its project's
// own cap. Caller holds admitMu.
func (s *Service) countDispatchableLocked(ctx context.Context) int {
	type svcKey struct{ ns, project, service string }
	keyOf := func(u *unstructured.Unstructured) svcKey {
		project, _, _ := unstructured.NestedString(u.Object, "spec", "project")
		service, _, _ := unstructured.NestedString(u.Object, "spec", "service")
		return svcKey{u.GetNamespace(), project, service}
	}
	if s.Kube == nil {
		return 0
	}
	lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	waiting := map[svcKey]bool{}
	for _, u := range s.listBuildsForAdmission(lctx, "", "", LabelBuildState+"=queued") {
		if !ciGateHolds(&kube.KusoBuild{ObjectMeta: metav1.ObjectMeta{Annotations: u.GetAnnotations()}}) {
			waiting[keyOf(u)] = true
		}
	}
	if len(waiting) == 0 {
		return 0
	}
	for _, u := range s.listBuildsForAdmission(lctx, "", "", "!"+LabelBuildState) {
		delete(waiting, keyOf(u))
	}
	room := map[string]int{}
	n := 0
	for k := range waiting {
		left, seen := room[k.project]
		if !seen {
			left = 1 << 30
			if c := s.projectBuildCap(lctx, k.project); c > 0 {
				left = c - s.countActiveBuildsForProjectLocked(lctx, k.project)
			}
		}
		if left > 0 {
			n++
		}
		room[k.project] = left - 1
	}
	return n
}
