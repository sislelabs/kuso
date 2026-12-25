package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"kuso/server/internal/audit"
	"kuso/server/internal/kube"
)

// configRepo is a GitHub repo as a push sees it: kuso.yaml per commit, the
// head of main, and the commit statuses kuso posts.
type configRepo struct {
	files    map[string]string
	head     string
	statuses []string
}

func (g *configRepo) RoundTrip(r *http.Request) (*http.Response, error) {
	code, out := 404, any(map[string]string{"message": "Not Found"})
	switch {
	case strings.HasSuffix(r.URL.Path, "/contents/kuso.yaml"):
		if y, ok := g.files[r.URL.Query().Get("ref")]; ok {
			code, out = 200, map[string]string{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(y))}
		}
	case strings.HasSuffix(r.URL.Path, "/branches/main") && g.head != "":
		code, out = 200, map[string]any{"name": "main", "commit": map[string]string{"sha": g.head}}
	case strings.Contains(r.URL.Path, "/statuses/"):
		var st struct{ State, Context, Description string }
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			return nil, err
		}
		_, sha, _ := strings.Cut(r.URL.Path, "/statuses/")
		g.statuses = append(g.statuses, fmt.Sprintf("%.1s %s %s: %s", sha, st.Context, st.State, st.Description))
		code, out = 201, map[string]string{}
	}
	b, err := json.Marshal(out)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, err
}

func configPushHarness(t *testing.T, repo *configRepo) (*Dispatcher, func(sha string)) {
	t.Helper()
	d, proj := scopeHarness(t, false)
	ctx := context.Background()
	proj.Spec.GitHub = &kube.KusoProjectGithubSpec{InstallationID: 7}
	seed := typedSeed(kube.GVRProjects, "KusoProject", proj)
	if _, err := d.Kube.Dynamic.Resource(seed.gvr).Namespace("kuso").Update(ctx, seed.obj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	d.Client = &Client{cfg: &Config{}, transports: map[int64]http.RoundTripper{7: repo}}
	d.Builds = nil
	return d, func(sha string) {
		t.Helper()
		body := fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"full_name":"org/app"},"pusher":{"name":"dev"},"head_commit":{"id":%q,"message":"m"}}`, sha, sha)
		if err := d.Dispatch(ctx, "push", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
}

func webVarA(t *testing.T, d *Dispatcher) string {
	t.Helper()
	svc, err := d.Kube.GetKusoService(context.Background(), "kuso", "shop-web")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range svc.Spec.EnvVars {
		if e.Name == "A" {
			return e.Value
		}
	}
	return ""
}

func TestPushedConfig_OldPushDoesNotRevertNewerFile(t *testing.T) {
	old, latest, ignored := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	newFile := strings.Replace(scopeBaseline, "A: '1'", "A: 'new'", 1)
	repo := &configRepo{head: old, files: map[string]string{
		old: strings.Replace(scopeBaseline, "A: '1'", "A: 'old'", 1), latest: newFile, ignored: newFile,
	}}
	d, push := configPushHarness(t, repo)
	push(old)
	if got := webVarA(t, d); got != "old" {
		t.Fatalf("first push: A=%q", got)
	}
	repo.head = ignored
	push(latest) // a commit with the same file came after it
	if got := webVarA(t, d); got != "new" {
		t.Fatalf("second push: A=%q", got)
	}
	push(old)
	if got := webVarA(t, d); got != "new" {
		t.Errorf("delivering the old push again set A=%q", got)
	}
	repo.head, repo.statuses = "", nil // GitHub can't say what the head is
	push(old)
	if got := webVarA(t, d); got != "new" {
		t.Errorf("the old push without a readable head set A=%q", got)
	}
	if len(repo.statuses) != 1 || !strings.Contains(repo.statuses[0], "failure") {
		t.Errorf("nothing says the file was not applied: %q", repo.statuses)
	}
}

func TestPushedConfig_ResultIsOnTheCommit(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for name, tc := range map[string]struct{ file, want string }{
		"applied":      {scopeBaseline, "a kuso/kuso.yml success: kuso.yaml applied"},
		"broken file":  {strings.Replace(scopeBaseline, "port: 8080", "prot: 8080", 1), "a kuso/kuso.yml failure: kuso.yaml not applied: parse kuso.yaml:"},
		"unknown name": {strings.Replace(scopeBaseline, "project: shop", "project: shpo", 1), `a kuso/kuso.yml failure: kuso.yaml not applied: kuso.yaml project "shpo"`},
		"refused":      {strings.Replace(scopeBaseline, "org/docs", "org/other", 1), "a kuso/kuso.yml failure: kuso.yaml not applied: it names a repo"},
		"partly": {strings.Replace(scopeBaseline, "kind: postgres}\n", "kind: postgres}\n  - {name: cache, kind: redis}\n", 1),
			"a kuso/kuso.yml failure: kuso.yaml partly applied, failed: create addon:cache"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &configRepo{head: sha, files: map[string]string{sha: tc.file}}
			d, push := configPushHarness(t, repo)
			d.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoaddons", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, fmt.Errorf("denied by 10.0.0.1")
			})
			push(sha)
			if len(repo.statuses) != 1 || !strings.HasPrefix(repo.statuses[0], tc.want) {
				t.Errorf("statuses = %q, want one starting %q", repo.statuses, tc.want)
			}
			if strings.Contains(strings.Join(repo.statuses, ""), "10.0.0.1") {
				t.Error("the commit shows a cluster error")
			}
		})
	}
}

func TestPushedConfig_FailuresAreAudited(t *testing.T) {
	database := openTestDB(t)
	sha := strings.Repeat("a", 40)
	for name, tc := range map[string]struct{ file, want string }{
		"broken file": {strings.Replace(scopeBaseline, "port: 8080", "prot: 8080", 1), "not applied: parse kuso.yaml: "},
		"partly":      {strings.Replace(scopeBaseline, "kind: postgres}\n", "kind: postgres}\n  - {name: cache, kind: redis}\n", 1), "create addon:cache: create addon: denied"},
	} {
		t.Run(name, func(t *testing.T) {
			d, push := configPushHarness(t, &configRepo{head: sha, files: map[string]string{sha: tc.file}})
			if _, err := database.Exec(`TRUNCATE "Audit" CASCADE`); err != nil {
				t.Fatal(err)
			}
			d.Audit = &audit.Service{DB: database, Enabled: true}
			d.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoaddons", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, fmt.Errorf("denied")
			})
			push(sha)
			rows, _, _, err := d.Audit.GetForProject(context.Background(), "shop", 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Severity != "warn" || !strings.Contains(rows[0].Message, tc.want) || !strings.Contains(rows[0].Message, "GitHub user dev at "+sha) {
				t.Errorf("audit rows = %+v, want one warning with %q", rows, tc.want)
			}
		})
	}
}
