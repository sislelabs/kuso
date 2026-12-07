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
	p.Spec.Previews = &kube.KusoPreviewsSpec{Enabled: true}
	return p
}

func withPreviews(p kube.KusoProject, spec *kube.KusoPreviewsSpec) kube.KusoProject {
	p.Spec.Previews = spec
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
		resolve  func(owner, repo string) int64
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
		{
			name:     "previews off on the project caps automerge at minor",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}), &kube.KusoPreviewsSpec{Enabled: false})},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name:     "previews on everywhere keeps automerge all",
			projects: []kube.KusoProject{proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"})},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "all"}}}},
		},
		{
			name:     "previews off keeps an explicit automerge off",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "off"}), nil)},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "off"}}}},
		},
		{
			name:     "no previews block on the project caps automerge at minor",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}), nil)},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name:     "one service with previews disabled caps the shared repo at minor",
			projects: []kube.KusoProject{proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"})},
			services: []kube.KusoService{
				svc("p", "web", &kube.KusoRepoRef{URL: repoURL, Path: "apps/web"}, nil),
				func() kube.KusoService {
					s := svc("p", "api", &kube.KusoRepoRef{URL: repoURL, Path: "apps/api"}, nil)
					s.Spec.Previews = &kube.KusoServicePreviews{Disabled: true}
					return s
				}(),
			},
			want: []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "previews off in another project sharing the repo caps it at minor",
			projects: []kube.KusoProject{
				proj("a", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}),
				withPreviews(proj("b", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}), nil),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "opted-out service without previews does not block automerge",
			projects: []kube.KusoProject{
				proj("a", repoURL, 7, nil),
				withPreviews(proj("b", repoURL, 7, &kube.KusoDependencyUpdates{Enabled: boolp(false)}), nil),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "triggers missing the default branch cap automerge at minor",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"}), &kube.KusoPreviewsSpec{
				Enabled: true, Triggers: []kube.KusoPreviewTrigger{{Branch: "develop"}},
			})},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "triggers covering the service default branch keep automerge",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, nil), &kube.KusoPreviewsSpec{
				Enabled: true, Triggers: []kube.KusoPreviewTrigger{{Branch: "develop"}, {Branch: "master"}},
			})},
			services: []kube.KusoService{svc("p", "web", &kube.KusoRepoRef{URL: repoURL, DefaultBranch: "master"}, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name: "requireLabel keeps automerge and labels the PRs",
			projects: []kube.KusoProject{withPreviews(proj("p", repoURL, 7, nil), &kube.KusoPreviewsSpec{
				Enabled: true, RequireLabel: " preview ",
			})},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor", Labels: []string{"preview"}}}}},
		},
		{
			name:     "env-group clone service needs no preview",
			projects: []kube.KusoProject{proj("p", repoURL, 7, &kube.KusoDependencyUpdates{Automerge: "all"})},
			services: []kube.KusoService{
				svc("p", "web", nil, nil),
				func() kube.KusoService {
					s := svc("p", "web-staging", nil, nil)
					s.Labels = map[string]string{kube.LabelEnv: "staging"}
					s.Spec.Previews = &kube.KusoServicePreviews{Disabled: true}
					return s
				}(),
			},
			want: []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "all"}}}},
		},
		{
			name: "owner and repo case variants are one repo, lowercased",
			projects: []kube.KusoProject{
				proj("a", "https://github.com/O/R", 7, &kube.KusoDependencyUpdates{Automerge: "all"}),
				proj("b", "https://github.com/o/r", 7, &kube.KusoDependencyUpdates{Automerge: "off"}),
			},
			services: []kube.KusoService{svc("a", "web", nil, nil), svc("b", "web", nil, nil)},
			want:     []Run{{InstallationID: 7, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "off"}}}},
		},
		{
			name:     "resolver fills in an unpinned installation",
			projects: []kube.KusoProject{proj("p", "https://github.com/O/R", 0, nil)},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			resolve: func(owner, repo string) int64 {
				if owner == "O" && repo == "R" {
					return 5
				}
				return 0
			},
			want: []Run{{InstallationID: 5, Repos: []RepoPolicy{{Owner: "o", Repo: "r", Automerge: "minor"}}}},
		},
		{
			name:     "resolver finding nothing drops the repo",
			projects: []kube.KusoProject{proj("p", repoURL, 0, nil)},
			services: []kube.KusoService{svc("p", "web", nil, nil)},
			resolve:  func(owner, repo string) int64 { return 0 },
			want:     nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Plan(tc.projects, tc.services, tc.resolve)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Plan =\n %+v\nwant\n %+v", got, tc.want)
			}
		})
	}
}
