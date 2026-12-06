package kusoCli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
	"kuso/pkg/kusoApi"
)

func noticeFixture(t *testing.T, server string) (*bytes.Buffer, string) {
	t.Helper()
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUSO_NO_UPDATE_NOTICE", "")
	var buf bytes.Buffer
	day := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	noticeOut, noticeNow = &buf, func() time.Time { return day }
	noticeWorkDir = func() (string, error) { return repo, nil }
	api = &kusoApi.KusoClient{ServerVersion: server}
	t.Cleanup(func() {
		noticeOut, noticeNow, noticeWorkDir, api = os.Stderr, time.Now, os.Getwd, nil
	})
	return &buf, repo
}

func TestNoticeOutdatedCLIOncePerDay(t *testing.T) {
	buf, _ := noticeFixture(t, "v9.0.0")
	cmd := &cobra.Command{Use: "status"}
	noticeOutdated(cmd, []string{"status", "shop"})
	want := "kuso CLI " + version.GetVersion() + " is older than the server (v9.0.0): update with kuso self-update"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("want %q, got %q", want, buf.String())
	}
	buf.Reset()
	noticeOutdated(cmd, []string{"status", "shop"})
	if buf.Len() != 0 {
		t.Fatalf("second run the same day printed %q", buf.String())
	}
}

func TestNoticeQuietWhenCurrentJSONOrSilenced(t *testing.T) {
	buf, _ := noticeFixture(t, version.GetVersion())
	noticeOutdated(&cobra.Command{Use: "status"}, nil)
	if buf.Len() != 0 {
		t.Fatalf("same version printed %q", buf.String())
	}
	api.ServerVersion = "v9.0.0"
	noticeOutdated(&cobra.Command{Use: "status"}, []string{"status", "-o", "json"})
	if buf.Len() != 0 {
		t.Fatalf("-o json printed %q", buf.String())
	}
	t.Setenv("KUSO_NO_UPDATE_NOTICE", "1")
	noticeOutdated(&cobra.Command{Use: "status"}, nil)
	if buf.Len() != 0 {
		t.Fatalf("KUSO_NO_UPDATE_NOTICE=1 printed %q", buf.String())
	}
}

func TestNoticeOldProjectSkill(t *testing.T) {
	buf, repo := noticeFixture(t, "")
	skill := filepath.Join(repo, ".claude", "skills", "kuso")
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("This skill is current to **v0.18.4**. Run"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, ".installed"), []byte("ref: v0.18.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	noticeOutdated(&cobra.Command{Use: "status"}, nil)
	if !strings.Contains(buf.String(), "is v0.18.4, older than this CLI") || !strings.Contains(buf.String(), "kuso self-update --skills-only") {
		t.Fatalf("want the skill refresh notice, got %q", buf.String())
	}
}

func TestNoNoticeForLinkedProjectSkill(t *testing.T) {
	buf, repo := noticeFixture(t, "")
	target := filepath.Join(t.TempDir(), "skills", "kuso")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "SKILL.md"), []byte("This skill is current to **v0.18.4**. Run"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, ".claude", "skills", "kuso")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	noticeOutdated(&cobra.Command{Use: "status"}, nil)
	if strings.Contains(buf.String(), "--skills-only") {
		t.Fatalf("a linked skill got the refresh notice the refresh would ignore: %q", buf.String())
	}
}

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.42.3", "v0.53.1", true},
		{"v0.53.1", "v0.53.1", false},
		{"v0.9.0", "v0.10.0", true},
		{"dev", "v0.53.1", false},
		{"v0.53.1", "", false},
	} {
		if got := versionLess(c.a, c.b); got != c.want {
			t.Errorf("versionLess(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestNoticeLeavesItToAutoUpdate(t *testing.T) {
	buf, _ := noticeFixture(t, "v9.0.0")
	t.Setenv("KUSO_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	cliIsRelease = func() bool { return true }
	t.Cleanup(func() { cliIsRelease = version.IsReleaseBuild })
	noticeOutdated(&cobra.Command{Use: "status"}, []string{"status", "shop"})
	if buf.Len() != 0 {
		t.Fatalf("auto-update is on, yet the notice printed %q", buf.String())
	}
	t.Setenv("KUSO_AUTO_UPDATE", "0")
	noticeOutdated(&cobra.Command{Use: "status"}, []string{"status", "shop"})
	if !strings.Contains(buf.String(), "update with kuso self-update") {
		t.Fatalf("auto-update off: got %q", buf.String())
	}
}
