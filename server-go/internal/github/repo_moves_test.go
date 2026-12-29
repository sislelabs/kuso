package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

func repoPush(id int64, fullName, sha string) []byte {
	return fmt.Appendf(nil, `{"ref":"refs/heads/main","after":%q,"repository":{"id":%d,"full_name":%q},"installation":{"id":5}}`,
		strings.Repeat(sha, 40), id, fullName)
}

func buildCount(t *testing.T, d *Dispatcher, project, service string) int {
	t.Helper()
	bs, err := d.Builds.List(context.Background(), project, service)
	if err != nil {
		t.Fatal(err)
	}
	return len(bs)
}

func serviceRepo(t *testing.T, d *Dispatcher, name string) *kube.KusoService {
	t.Helper()
	s, err := d.Kube.GetKusoService(context.Background(), "kuso", name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPush_FollowsARenamedRepository(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha.git", "main", false, 0),
		seedSvc("alpha", "web"),
		seedSvcWithRepo("alpha", "api", "https://github.com/example/api", nil))
	ctx := context.Background()
	steps := []struct {
		event, name string
		body        []byte
		web, api    int
	}{
		{"push", "first pushes record the ids", repoPush(9, "example/alpha", "1"), 1, 0},
		{"push", "", repoPush(10, "example/api", "2"), 1, 1},
		{"push", "default repo renamed", repoPush(9, "example/beta", "3"), 2, 1},
		{"push", "own repo renamed", repoPush(10, "Example/API-v2", "4"), 2, 2},
		{"repository", "renamed again", []byte(`{"action":"renamed","repository":{"id":9,"full_name":"example/gamma"},"installation":{"id":5}}`), 2, 2},
		{"push", "", repoPush(9, "example/gamma", "5"), 3, 2},
		{"push", "another repo takes an old name", repoPush(77, "example/alpha", "6"), 3, 2},
	}
	for _, s := range steps {
		if err := d.Dispatch(ctx, s.event, s.body); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if web, api := buildCount(t, d, "alpha", "web"), buildCount(t, d, "alpha", "api"); web != s.web || api != s.api {
			t.Fatalf("%q: %d web and %d api builds, want %d and %d", s.name, web, api, s.web, s.api)
		}
	}
	p, err := d.Kube.GetKusoProject(ctx, "kuso", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Spec.DefaultRepo.URL; got != "https://github.com/example/gamma.git" {
		t.Errorf("default repo = %s", got)
	}
	if got := serviceRepo(t, d, "alpha-api").Spec.Repo.URL; got != "https://github.com/Example/API-v2" {
		t.Errorf("api's repo = %s", got)
	}
}

func TestEvents_OfARepositoryThatTookTheNameAreIgnored(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), seedSvc("alpha", "web"),
		seedProj("other", "https://github.com/example/other", "main", false, 0), seedSvc("other", "web"))
	rec := &recordingEmitter{}
	d.Notifier = rec
	ctx := context.Background()
	if err := d.Dispatch(ctx, "push", repoPush(9, "example/alpha", "1")); err != nil {
		t.Fatal(err)
	}
	rec.events = nil
	pr := []byte(`{"action":"opened","number":3,"pull_request":{"state":"open","head":{"ref":"x","sha":"` + strings.Repeat("7", 40) +
		`","repo":{"full_name":"example/alpha"}},"base":{"ref":"main","repo":{"full_name":"example/alpha"}},"user":{"login":"m"},"author_association":"OWNER"},` +
		`"repository":{"id":77,"full_name":"example/alpha"},"installation":{"id":5}}`)
	for range 2 {
		if err := d.Dispatch(ctx, "push", repoPush(77, "example/alpha", "2")); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Dispatch(ctx, "pull_request", pr); err != nil {
		t.Fatal(err)
	}
	if n := buildCount(t, d, "alpha", "web"); n != 1 {
		t.Errorf("%d builds, want only the first repository's", n)
	}
	if len(rec.events) != 1 || rec.events[0].Project != "alpha" || !strings.Contains(rec.events[0].Title, "example/alpha") {
		t.Errorf("notifications = %+v, want one naming the repository", rec.events)
	}
}

// Services set up before the ids were recorded: GitHub is asked what the
// old name stands for.
func TestPush_RenameBeforeTheIDWasRecorded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, repo string // GET /repos/example/alpha
		status     int
		builds     int
	}{
		{"same repository", `{"id":9,"full_name":"moved/beta"}`, 200, 1},
		{"another repository has the name", `{"id":77,"full_name":"example/alpha"}`, 200, 0},
		{"no answer", `{}`, 404, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/installations/5/access_tokens"):
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`))
				case strings.HasSuffix(r.URL.Path, "/repos/example/alpha"):
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.repo))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			d := newDispatcher(t,
				seedProj("alpha", "", "main", false, 0),
				seedSvcWithRepo("alpha", "web", "https://github.com/example/alpha", nil))
			d.Client = testClient(t, srv.URL)
			if err := d.Dispatch(context.Background(), "push", repoPush(9, "moved/beta", "1")); err != nil {
				t.Fatal(err)
			}
			if n := buildCount(t, d, "alpha", "web"); n != c.builds {
				t.Errorf("%d builds, want %d", n, c.builds)
			}
			s := serviceRepo(t, d, "alpha-web")
			if moved := s.Spec.Repo.URL == "https://github.com/moved/beta"; moved != (c.builds == 1) {
				t.Errorf("repo = %s", s.Spec.Repo.URL)
			}
			// The old account's installation can't read a transferred repo.
			if c.builds == 1 && (s.Spec.Github == nil || s.Spec.Github.InstallationID != 5) {
				t.Errorf("installation = %+v, want the new account's", s.Spec.Github)
			}
		})
	}
}

// Every service of the project has to accept the new repository, so the
// notification names the ones that didn't, again after one of them did.
func TestEvents_NotificationNamesWhatStillHoldsTheOldRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const u = "https://github.com/example/alpha"
	d := newDispatcher(t, seedProj("alpha", "", "main", false, 0),
		seedSvcWithRepo("alpha", "web", u, nil), seedSvcWithRepo("alpha", "api", u, nil))
	rec := &recordingEmitter{}
	d.Notifier = rec
	push := func(id int64, sha string) {
		t.Helper()
		if err := d.Dispatch(ctx, "push", repoPush(id, "example/alpha", sha)); err != nil {
			t.Fatal(err)
		}
	}
	push(9, "1")
	push(77, "2")
	push(77, "3")
	if _, err := d.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(s *kube.KusoService) error {
		delete(s.Annotations, kube.AnnotationGithubRepo) // what `service set --repo <same URL>` does
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	push(77, "4")
	var said []string
	for _, e := range rec.events {
		if strings.HasPrefix(e.Title, "Not deployed") {
			said = append(said, e.Body)
		}
	}
	const web, api = "service set alpha web --repo", "service set alpha api --repo"
	if len(said) != 2 || !strings.Contains(said[0], web) || !strings.Contains(said[0], api) || strings.Contains(said[1], web) || !strings.Contains(said[1], api) {
		t.Errorf("notifications: %q", said)
	}
}
