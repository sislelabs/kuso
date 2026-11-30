package builds

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// lineage is a GitHub whose commits sit on one line: commits[i] is the
// parent of commits[i+1]. Short SHAs resolve like on the compare API.
type lineage struct {
	head    string
	commits []string
	err     error
}

func (l *lineage) CheckRepoAccess(context.Context, int64, string, string) error { return nil }
func (l *lineage) ResolveBranchSHA(context.Context, int64, string, string, string) (string, error) {
	return l.head, l.err
}
func (l *lineage) at(c string) int {
	for i := range l.commits {
		if strings.HasPrefix(l.commits[i], c) {
			return i
		}
	}
	return -1
}
func (l *lineage) CommitOnBranch(_ context.Context, _ int64, _, _, branch, sha string) (bool, error) {
	b, s := l.at(branch), l.at(sha)
	return b >= 0 && s >= 0 && s <= b, nil
}

// CON-08: a late or redelivered push must not build over a newer commit of
// the same branch, and nothing else may be dropped.
func TestCreate_LatePushDoesNotReplaceNewerCommit(t *testing.T) {
	t.Parallel()
	older, newer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	line := []string{older, newer}
	built := func(phase string) *kube.KusoBuild {
		return &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-new", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web", LabelBuildState: "done"},
				Annotations: map[string]string{annPhase: phase,
					annTriggeredAt: time.Now().UTC().Format(time.RFC3339Nano)}},
			Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: newer, Branch: "main", Done: true},
		}
	}
	liveEnv := func(tag string) seed {
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"}},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Branch: "main",
				Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: tag}},
		})
	}
	push := CreateBuildRequest{Branch: "main", Ref: older, TriggeredBy: "webhook"}
	with := func(mut func(*CreateBuildRequest)) CreateBuildRequest { r := push; mut(&r); return r }
	cases := []struct {
		name string
		gh   *lineage
		seed seed
		req  CreateBuildRequest
		skip bool
	}{
		{"newer commit built", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), push, true},
		{"newer commit building", &lineage{head: newer, commits: line}, seedBuild(built("running")), push, true},
		{"newer commit live, its build swept", &lineage{head: newer, commits: line}, liveEnv(newer[:12] + "-x1"), push, true},
		{"newer commit failed", &lineage{head: newer, commits: line}, seedBuild(built("failed")), push, false},
		{"newer push built nothing here (watch paths)", &lineage{head: newer, commits: line}, liveEnv(strings.Repeat("c", 12)), push, false},
		{"branch moved back to this commit", &lineage{head: older, commits: line}, seedBuild(built("succeeded")), push, false},
		{"force push", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), with(func(r *CreateBuildRequest) { r.Forced = true }), false},
		{"unrelated histories", &lineage{head: newer, commits: []string{newer}}, seedBuild(built("succeeded")), push, false},
		{"GitHub unreachable", &lineage{err: errors.New("502"), commits: line}, seedBuild(built("succeeded")), push, false},
		{"someone rebuilds the old commit", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), with(func(r *CreateBuildRequest) { r.TriggeredBy = "user" }), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 42), seedService("alpha", "web"), tc.seed)
			s.RepoAccess = tc.gh
			_, err := s.Create(context.Background(), "alpha", "web", tc.req)
			if tc.skip && !errors.Is(err, ErrConflict) {
				t.Errorf("err = %v, want the older push refused", err)
			}
			if !tc.skip && err != nil {
				t.Errorf("err = %v, want a build", err)
			}
		})
	}
}
