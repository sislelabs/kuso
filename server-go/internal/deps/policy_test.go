package deps

import (
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func boolp(b bool) *bool { return &b }

func proj(name, repoURL string, inst int64, du *kube.KusoDependencyUpdates) kube.KusoProject {
	p := kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if repoURL != "" {
		p.Spec.DefaultRepo = &kube.KusoRepoRef{URL: repoURL}
	}
	if inst > 0 {
		p.Spec.GitHub = &kube.KusoProjectGithubSpec{InstallationID: inst}
	}
	p.Spec.DependencyUpdates = du
	return p
}

func svc(project, name string, repo *kube.KusoRepoRef, du *kube.KusoDependencyUpdates) kube.KusoService {
	s := kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: project + "-" + name}}
	s.Spec.Project = project
	s.Spec.Repo = repo
	s.Spec.DependencyUpdates = du
	return s
}

const repoURL = "https://github.com/o/r"

func TestPlan(t *testing.T) {
	off := &kube.KusoDependencyUpdates{Enabled: boolp(false)}
	cases := []struct {
		name     string
		projects []kube.KusoProject
		services []kube.KusoService
		want     []Run
	}{
		{
			name:     "opted-out service path is ignored in a shared repo",
			projects: []kube.KusoProject{proj("p", repoURL, 7, nil)},
			services: []kube.KusoService{
				svc("p", "web", &kube.KusoRepoRef{URL: repoURL, Path: "apps/web"}, nil),
				svc("p", "api", &kube.KusoRepoRef{URL: repoURL, Path: "./apps/api/"}, off),
			},
			want: []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor", IgnorePaths: []string{"apps/api/**"}}}}},
		},
		{
			name:     "service path without URL borrows only the project URL",
			projects: []kube.KusoProject{proj("p", repoURL, 7, nil)},
			services: []kube.KusoService{
				svc("p", "web", &kube.KusoRepoRef{Path: "apps/web"}, nil),
				svc("p", "api", &kube.KusoRepoRef{Path: "apps/api"}, off),
			},
			want: []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor", IgnorePaths: []string{"apps/api/**"}}}}},
		},
		{
			name:     "repo absent when every service opted out",
			projects: []kube.KusoProject{proj("p", repoURL, 7, nil)},
			services: []kube.KusoService{
				svc("p", "web", &kube.KusoRepoRef{URL: repoURL, Path: "apps/web"}, off),
				svc("p", "api", &kube.KusoRepoRef{URL: repoURL, Path: "apps/api"}, off),
			},
			want: nil,
		},
		{
			name:     "service enable overrides project disable",
			projects: []kube.KusoProject{proj("p", repoURL, 7, off)},
			services: []kube.KusoService{svc("p", "web", nil, &kube.KusoDependencyUpdates{Enabled: boolp(true)})},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "strictest automerge wins across projects",
			projects: []kube.KusoProject{
				proj("a", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}),
				proj("b", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "off"}),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "off"}}}},
		},
		{
			name: "strictest automerge wins regardless of order",
			projects: []kube.KusoProject{
				proj("a", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "off"}),
				proj("b", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "off"}}}},
		},
		{
			name: "all vs minor yields minor",
			projects: []kube.KusoProject{
				proj("a", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}),
				proj("b", repoURL, 7, nil),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name:     "unset everywhere defaults to minor",
			projects: []kube.KusoProject{proj("p", repoURL, 7, nil)},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "gitlab and no-installation repos are absent",
			projects: []kube.KusoProject{
				proj("gl", "https://gitlab.com/o/r", 7, nil),
				proj("noinst", repoURL, 0, nil),
			},
			services: []kube.KusoService{svc("gl", "web", nil, nil), svc("noinst", "web", nil, nil)},
			want:     nil,
		},
		{
			name:     "service installation overrides project and runs sort by installation then repo",
			projects: []kube.KusoProject{proj("p", "https://github.com/o/z", 9, nil)},
			services: []kube.KusoService{
				svc("p", "web", nil, nil),
				func() kube.KusoService {
					s := svc("p", "api", &kube.KusoRepoRef{URL: "git@github.com:o/b.git"}, nil)
					s.Spec.Github = &kube.KusoServiceGithubSpec{InstallationID: 3}
					return s
				}(),
				svc("p", "cron", &kube.KusoRepoRef{URL: "https://github.com/o/a"}, nil),
			},
			want: []Run{
				{InstallationID: 3, Repos: []RepoPolicy{{Owner: "o", Repo: "b", Automerge: "minor"}}},
				{InstallationID: 9, Repos: []RepoPolicy{{Owner: "o", Repo: "a", Automerge: "minor"}, {Owner: "o", Repo: "z", Automerge: "minor"}}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Plan(tc.projects, tc.services)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Plan =\n %+v\nwant\n %+v", got, tc.want)
			}
		})
	}
}
