package github

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v66/github"
)

// bumpServer fakes the PR list plus per-SHA check runs and statuses.
func bumpServer(t *testing.T, pulls string, checkRuns, statuses map[string]string) *gogithub.Client {
	return fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/repos/acme/shop/pulls"):
			if got := r.URL.Query().Get("state"); got != "open" {
				t.Errorf("state = %q, want open", got)
			}
			_, _ = w.Write([]byte(pulls))
		case strings.HasSuffix(p, "/check-runs"):
			sha := strings.TrimSuffix(p[strings.LastIndex(p, "/commits/")+len("/commits/"):], "/check-runs")
			runs := checkRuns[sha]
			if runs == "" {
				runs = "[]"
			}
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":` + runs + `}`))
		case strings.HasSuffix(p, "/status"):
			sha := strings.TrimSuffix(p[strings.LastIndex(p, "/commits/")+len("/commits/"):], "/status")
			sts := statuses[sha]
			if sts == "" {
				sts = "[]"
			}
			_, _ = w.Write([]byte(`{"state":"pending","statuses":` + sts + `}`))
		default:
			t.Errorf("unexpected request %s", p)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func pr(number int, head, sha, title, labels string) string {
	if labels == "" {
		labels = "[]"
	}
	return `{"number":` + strconv.Itoa(number) + `,"title":"` + title + `","html_url":"https://github.com/acme/shop/pull/` + strconv.Itoa(number) +
		`","created_at":"2026-12-01T10:00:00Z","labels":` + labels + `,"head":{"ref":"` + head + `","sha":"` + sha + `"}}`
}

func TestListBumpPRs_FiltersHeadPrefix(t *testing.T) {
	t.Parallel()
	pulls := "[" + strings.Join([]string{
		pr(1, "renovate/react-19.x", "s1", "Update react to v19 (major)", ""),
		pr(2, "feature/renovate-ui", "s2", "Redo the UI", ""),
		pr(3, "renovate/lodash-4.x", "s3", "Update lodash to v4.17.21", ""),
		pr(4, "renovate/", "s4", "bare prefix", ""),
		pr(5, "renovate/pg-16.x", "s5", "Update pg", `[{"name":"major"}]`),
		pr(6, "renovate/all-non-major-dependencies", "s6", "Update all non-major dependencies", ""),
		pr(7, "renovate/major-react-monorepo", "s7", "Update react monorepo", ""),
	}, ",") + "]"
	gh := bumpServer(t, pulls, nil, nil)
	got, err := listBumpPRs(context.Background(), gh, "acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	var nums []int
	for _, p := range got {
		nums = append(nums, p.Number)
	}
	if len(got) != 5 || nums[0] != 1 || nums[1] != 3 || nums[2] != 5 || nums[3] != 6 || nums[4] != 7 {
		t.Fatalf("PRs = %v, want [1 3 5 6 7]", nums)
	}
	first := got[0]
	if first.Repo != "acme/shop" || first.HeadRef != "renovate/react-19.x" || first.SHA != "s1" ||
		first.URL != "https://github.com/acme/shop/pull/1" || first.OpenedAt.IsZero() {
		t.Errorf("first = %+v", first)
	}
	var majors []bool
	for _, p := range got {
		majors = append(majors, p.Major)
	}
	if want := []bool{true, false, true, false, true}; !reflect.DeepEqual(majors, want) {
		t.Errorf("major = %v, want %v", majors, want)
	}
}

// cli-14: a repo's PRs were read one after the other, and a listing of the
// whole fleet took 20 seconds.
func TestListBumpPRs_ReadsStatesAtOnce(t *testing.T) {
	t.Parallel()
	var waiting sync.WaitGroup
	waiting.Add(2)
	both := make(chan struct{})
	go func() { waiting.Wait(); close(both) }()
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/pulls"):
			_, _ = w.Write([]byte("[" + pr(1, "renovate/a", "s1", "a", "") + "," + pr(2, "renovate/b", "s2", "b", "") + "]"))
		case strings.HasSuffix(p, "/check-runs"):
			waiting.Done()
			select {
			case <-both:
			case <-time.After(2 * time.Second):
				t.Error("the second PR waited for the first")
			}
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
		default:
			_, _ = w.Write([]byte(`{"statuses":[]}`))
		}
	})
	got, err := listBumpPRs(context.Background(), gh, "acme", "shop")
	if err != nil || len(got) != 2 || got[0].Number != 1 || got[1].Number != 2 {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestListBumpPRs_StateFromStatuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		runs, sts  string
		wantState  string
		wantReason string
	}{
		{"all green", `[{"name":"test","status":"completed","conclusion":"success"}]`,
			`[{"context":"kuso/web (preview-pr-1)","state":"success"},{"context":"kuso/web deploy check","state":"success"}]`, "green", ""},
		{"nothing reported", `[]`, `[]`, "unchecked", "no CI or kuso preview ran on this PR"},
		{"check run failed", `[{"name":"lint","status":"completed","conclusion":"failure","output":{"title":"3 errors"}}]`, `[]`, "red", "3 errors"},
		{"status failure beats pending", `[{"name":"test","status":"in_progress"}]`,
			`[{"context":"kuso/web deploy check","state":"failure","description":"5xx rate 12% (was 0.1%)"}]`, "red", "5xx rate 12% (was 0.1%)"},
		{"status error without description", `[]`, `[{"context":"ci/jenkins","state":"error"}]`, "red", "ci/jenkins"},
		{"run in progress", `[{"name":"test","status":"queued"}]`, `[]`, "waiting", ""},
		{"status pending", `[]`, `[{"context":"ci/jenkins","state":"pending"}]`, "waiting", ""},
		{"kuso build without deploy check", `[]`, `[{"context":"kuso/web (preview-pr-1)","state":"success"}]`, "waiting", ""},
		{"build check green", `[]`, `[{"context":"kuso/web build check","state":"success","description":"Builds with the bump"}]`, "green", ""},
		{"build check green, preview not judged", `[]`,
			`[{"context":"kuso/web build check","state":"success"},{"context":"kuso/api (preview-pr-1)","state":"success"}]`, "waiting", ""},
		{"build check failed", `[]`, `[{"context":"kuso/web build check","state":"failure","description":"Build failed: tsc"}]`, "red", "Build failed: tsc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gh := bumpServer(t, "["+pr(1, "renovate/x-1.x", "abc", "Update x", "")+"]",
				map[string]string{"abc": c.runs}, map[string]string{"abc": c.sts})
			got, err := listBumpPRs(context.Background(), gh, "acme", "shop")
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].State != c.wantState || got[0].Reason != c.wantReason {
				t.Fatalf("got %+v, want state=%s reason=%q", got, c.wantState, c.wantReason)
			}
		})
	}
}
