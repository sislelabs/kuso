package kube

import "testing"

func TestGithubRepoBinding(t *testing.T) {
	t.Parallel()
	s := &KusoService{}
	const url = "https://user:tok@github.com/Acme/Web.git"
	BindGithubRepo(s, url, 9)
	for _, c := range []struct {
		url  string
		want int64
	}{
		{url, 9}, {"git@github.com:acme/web.git", 9},
		{"https://github.com/acme/other", 0}, {"https://gitlab.com/acme/web", 0}, {"https://evil.com#@github.com/acme/web", 0}, {"", 0},
	} {
		if got := BoundGithubRepoID(s.Annotations, c.url); got != c.want {
			t.Errorf("%s: id %d, want %d", c.url, got, c.want)
		}
	}
	for old, want := range map[string]string{
		url:                              "https://user:tok@github.com/New/Site.git",
		"git@github.com:acme/web.git":    "git@github.com:New/Site.git",
		"https://github.com/github/com/": "https://github.com/New/Site/",
		"https://gitlab.com/acme/web":    "https://gitlab.com/acme/web",
	} {
		if got := RenameGithubRepo(old, "New/Site"); got != want {
			t.Errorf("rename %s = %s, want %s", old, got, want)
		}
	}
}
