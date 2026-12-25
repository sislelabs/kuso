package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/audit"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// Events match services by repository name, and a name is only on loan:
// after a rename or transfer GitHub sends the new one, and the old one may
// go to another repository. GitHub's id stays, so it decides.

// repoLookupRetry is how long a repo name GitHub gave no answer for isn't
// asked about again.
const repoLookupRetry = time.Hour

// eventRepo is the repository an event is about.
type eventRepo struct {
	ID           int64
	FullName     string
	Installation int64
}

func parseEventRepo(body []byte) eventRepo {
	var p struct {
		Repository struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repository"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if json.Unmarshal(body, &p) != nil {
		return eventRepo{}
	}
	return eventRepo{ID: p.Repository.ID, FullName: p.Repository.FullName, Installation: p.Installation.ID}
}

// repoMoves is what one event's repository id changed: the URLs that now
// carry its new name (the informer cache may not have them yet), and the
// projects whose repository only shares its name with the event's.
type repoMoves struct {
	projectURL map[string]string // project name
	serviceURL map[string]string // service CR name
	refused    map[string]bool   // project name
}

type repoMovesKey struct{}

// listProjects is every project the event in ctx may touch.
func (d *Dispatcher) listProjects(ctx context.Context) ([]kube.KusoProject, error) {
	projects, err := d.Kube.ListKusoProjects(ctx, d.Namespace)
	m, _ := ctx.Value(repoMovesKey{}).(*repoMoves)
	if err != nil || m == nil {
		return projects, err
	}
	out := make([]kube.KusoProject, 0, len(projects))
	for _, p := range projects {
		if m.refused[p.Name] {
			continue
		}
		if u := m.projectURL[p.Name]; u != "" && p.Spec.DefaultRepo != nil {
			ref := *p.Spec.DefaultRepo
			ref.URL = u
			p.Spec.DefaultRepo = &ref
		}
		out = append(out, p)
	}
	return out, nil
}

// withMovedRepos puts the new URLs on items. Cached items are shared, so a
// changed one is a copy.
func withMovedRepos(ctx context.Context, items []unstructured.Unstructured) []unstructured.Unstructured {
	m, _ := ctx.Value(repoMovesKey{}).(*repoMoves)
	if m == nil {
		return items
	}
	for i := range items {
		if u := m.serviceURL[items[i].GetName()]; u != "" {
			c := items[i].DeepCopy()
			if unstructured.SetNestedField(c.Object, u, "spec", "repo", "url") == nil {
				items[i] = *c
			}
		}
	}
	return items
}

// trackRepo compares the event's repository with every GitHub repo kuso
// builds from. It records the id of a name it sees for the first time,
// follows a repository that proves by its id to be a renamed or moved one,
// and keeps the event away from projects that knew another repository under
// this name. A nil context means nothing could be checked.
func (d *Dispatcher) trackRepo(ctx context.Context, ev eventRepo) (context.Context, error) {
	if ev.ID == 0 || !kube.ValidGithubFullName(ev.FullName) {
		return ctx, nil
	}
	projects, err := d.Kube.ListKusoProjects(ctx, d.Namespace)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	name := strings.ToLower(ev.FullName)
	m := &repoMoves{projectURL: map[string]string{}, serviceURL: map[string]string{}, refused: map[string]bool{}}
	asked := map[string]int64{}
	var failed []error
	for i := range projects {
		p := &projects[i]
		var holders []string // what still names the other repository
		services, err := d.listProjectServices(ctx, p.Name)
		if err != nil {
			// Unchecked, so not acted on.
			m.refused[p.Name] = true
			failed = append(failed, fmt.Errorf("list services of %s: %w", p.Name, err))
			continue
		}
		// A service's own repo and the project's default one are held, and
		// so recorded and renamed, separately.
		check := func(holder string, annotations map[string]string, repoURL string) (bind, move bool) {
			held := kube.GithubFullName(repoURL)
			if held == "" {
				return false, false
			}
			bound := kube.BoundGithubRepoID(annotations, repoURL)
			if held == name {
				if bound != 0 && bound != ev.ID {
					m.refused[p.Name] = true
					holders = append(holders, holder)
				}
				return bound == 0, false
			}
			if bound == 0 {
				bound = d.lookupHeldRepo(ctx, ev.Installation, held, asked)
			}
			return false, bound == ev.ID
		}
		if p.Spec.DefaultRepo != nil {
			if bind, move := check("", p.Annotations, p.Spec.DefaultRepo.URL); bind || move {
				u, err := d.holdProjectRepo(ctx, p, services, ev)
				if err != nil && bind {
					d.Logger.Warn("record the id of a repository", "project", p.Name, "err", err)
				} else if err != nil {
					failed = append(failed, err)
				} else if move && u != "" {
					m.projectURL[p.Name] = u
					d.reportRepoMoved(ctx, p.Name, "", p.Spec.DefaultRepo.URL, ev)
				}
			}
		}
		for j := range services {
			s := &services[j]
			old, _, _ := unstructured.NestedString(s.Object, "spec", "repo", "url")
			short := strings.TrimPrefix(s.GetName(), p.Name+"-")
			bind, move := check(short, s.GetAnnotations(), old)
			if !bind && !move {
				continue
			}
			u, err := d.holdServiceRepo(ctx, p.Name, s.GetName(), old, ev)
			if err != nil && bind {
				d.Logger.Warn("record the id of a repository", "service", s.GetName(), "err", err)
			} else if err != nil {
				failed = append(failed, err)
			} else if move && u != "" {
				m.serviceURL[s.GetName()] = u
				d.reportRepoMoved(ctx, p.Name, short, old, ev)
			}
		}
		if len(holders) > 0 {
			d.reportForeignRepo(p.Name, holders, ev)
		}
	}
	return context.WithValue(ctx, repoMovesKey{}, m), errors.Join(failed...)
}

// lookupHeldRepo asks GitHub which repository held ("owner/name") is now;
// 0 = no answer. Only a repo without a recorded id needs it. GitHub answers
// for a renamed repo under its old name as long as nothing else has it.
func (d *Dispatcher) lookupHeldRepo(ctx context.Context, installation int64, held string, asked map[string]int64) int64 {
	if d.Client == nil || installation == 0 {
		return 0
	}
	if id, ok := asked[held]; ok {
		return id
	}
	asked[held] = 0
	key := fmt.Sprintf("%d/%s", installation, held)
	d.closedMu.Lock()
	recent := time.Since(d.repoUnknownAt[key]) < repoLookupRetry
	d.closedMu.Unlock()
	if recent {
		return 0
	}
	owner, repo, _ := strings.Cut(held, "/")
	id, _, err := d.Client.LookupRepo(ctx, installation, owner, repo)
	if err != nil {
		if errors.Is(err, ErrRepoNotFound) || errors.Is(err, ErrRepoForbidden) {
			d.closedMu.Lock()
			if d.repoUnknownAt == nil {
				d.repoUnknownAt = map[string]time.Time{}
			}
			d.repoUnknownAt[key] = time.Now()
			d.closedMu.Unlock()
		} else {
			d.Logger.Warn("look up a repository", "repo", held, "err", err)
		}
		return 0
	}
	asked[held] = id
	return id
}

// holdServiceRepo records ev's id on the service's repo and gives the URL
// ev's name. "" = the repo was changed meanwhile, or the service is going.
func (d *Dispatcher) holdServiceRepo(ctx context.Context, project, name, oldURL string, ev eventRepo) (string, error) {
	url := ""
	_, err := d.Kube.UpdateKusoServiceWithRetry(ctx, d.nsFor(ctx, project), name, func(s *kube.KusoService) error {
		url = ""
		if s.DeletionTimestamp != nil || s.Spec.Repo == nil || kube.GithubFullName(s.Spec.Repo.URL) != kube.GithubFullName(oldURL) {
			return nil
		}
		if movedOwner(oldURL, ev) {
			s.Spec.Github = &kube.KusoServiceGithubSpec{InstallationID: ev.Installation}
		}
		url = holdRepo(s, &s.Spec.Repo.URL, ev)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("record the repository of %s: %w", name, err)
	}
	return url, nil
}

// holdProjectRepo is holdServiceRepo for the project's default repo.
func (d *Dispatcher) holdProjectRepo(ctx context.Context, p *kube.KusoProject, services []unstructured.Unstructured, ev eventRepo) (string, error) {
	oldURL := p.Spec.DefaultRepo.URL
	if movedOwner(oldURL, ev) && p.Spec.GitHub != nil && p.Spec.GitHub.InstallationID != 0 && p.Spec.GitHub.InstallationID != ev.Installation {
		// Services on repos of the old owner keep its installation.
		for i := range services {
			u, _, _ := unstructured.NestedString(services[i].Object, "spec", "repo", "url")
			if u == "" || kube.GithubFullName(u) == kube.GithubFullName(oldURL) {
				continue
			}
			if _, err := d.Kube.UpdateKusoServiceWithRetry(ctx, d.nsFor(ctx, p.Name), services[i].GetName(), func(s *kube.KusoService) error {
				if s.Spec.Github == nil || s.Spec.Github.InstallationID == 0 {
					s.Spec.Github = &kube.KusoServiceGithubSpec{InstallationID: p.Spec.GitHub.InstallationID}
				}
				return nil
			}); err != nil {
				return "", fmt.Errorf("keep the GitHub installation of %s: %w", services[i].GetName(), err)
			}
		}
	}
	url := ""
	_, err := d.Kube.UpdateKusoProjectWithRetry(ctx, d.Namespace, p.Name, func(cur *kube.KusoProject) error {
		url = ""
		if cur.DeletionTimestamp != nil || cur.Spec.DefaultRepo == nil || kube.GithubFullName(cur.Spec.DefaultRepo.URL) != kube.GithubFullName(oldURL) {
			return nil
		}
		if movedOwner(oldURL, ev) && cur.Spec.GitHub != nil && cur.Spec.GitHub.InstallationID != 0 {
			cur.Spec.GitHub.InstallationID = ev.Installation
		}
		url = holdRepo(cur, &cur.Spec.DefaultRepo.URL, ev)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("record the repository of project %s: %w", p.Name, err)
	}
	return url, nil
}

// holdRepo puts ev's name in *url and its id on o.
func holdRepo(o metav1.Object, url *string, ev eventRepo) string {
	if kube.GithubFullName(*url) != strings.ToLower(ev.FullName) {
		*url = kube.RenameGithubRepo(*url, ev.FullName)
	}
	kube.BindGithubRepo(o, *url, ev.ID)
	return *url
}

// movedOwner reports whether ev's repo went to another account. The
// installation of the old one can't read it there.
func movedOwner(oldURL string, ev eventRepo) bool {
	from, _, _ := strings.Cut(kube.GithubFullName(oldURL), "/")
	to, _, _ := strings.Cut(ev.FullName, "/")
	return ev.Installation != 0 && !strings.EqualFold(from, to)
}

func (d *Dispatcher) reportRepoMoved(ctx context.Context, project, service, oldURL string, ev eventRepo) {
	from := kube.GithubFullName(oldURL)
	d.Logger.Info("repository was renamed on GitHub; following it", "project", project, "service", service, "from", from, "to", ev.FullName, "id", ev.ID)
	if d.Audit == nil {
		return
	}
	d.Audit.Log(ctx, audit.Entry{
		Severity: "info",
		Action:   "repo.renamed",
		Pipeline: project,
		App:      service,
		Resource: "repo",
		Message:  fmt.Sprintf("github.com/%s is now github.com/%s on GitHub (same repository, id %d); kuso deploys it under the new name", from, ev.FullName, ev.ID),
	})
}

// reportForeignRepo says that events of a repository that only took over the
// name are ignored, and what has to accept it first: holders are services, ""
// the project's default repository. Said again when some of them did.
func (d *Dispatcher) reportForeignRepo(project string, holders []string, ev eventRepo) {
	d.Logger.Warn("event ignored: another repository has the name of the one this project deploys", "project", project, "repo", ev.FullName, "id", ev.ID)
	key := fmt.Sprintf("%s#%d#%s", project, ev.ID, strings.Join(holders, ","))
	d.closedMu.Lock()
	if d.foreignReported == nil {
		d.foreignReported = map[string]bool{}
	}
	first := !d.foreignReported[key]
	d.foreignReported[key] = true
	d.closedMu.Unlock()
	if !first || d.Notifier == nil {
		return
	}
	accept := make([]string, 0, len(holders))
	for _, h := range holders {
		if h == "" {
			accept = append(accept, fmt.Sprintf("`kuso project update %s --repo`", project))
		} else {
			accept = append(accept, fmt.Sprintf("`kuso project service set %s %s --repo`", project, h))
		}
	}
	d.Notifier.Emit(builds.EventEnvelope{
		Type:  "build.failed",
		Title: "Not deployed: another repository is now called " + ev.FullName,
		Body: fmt.Sprintf("%s deployed the repository that had this name before. That one was renamed, moved or deleted, and kuso doesn't deploy the new one in its place. "+
			"If you want it to, run %s with the same URL; pushes start building once nothing in the project is left on the old one.", project, strings.Join(accept, " and ")),
		Project:  project,
		Severity: "warn",
	})
}
