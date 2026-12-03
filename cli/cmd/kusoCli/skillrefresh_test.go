package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkill(t *testing.T, dir, skillMD, stamp string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if stamp != "" {
		if err := os.WriteFile(filepath.Join(dir, ".installed"), []byte(stamp), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefreshSkillsTouchesOnlyOldKusoSkills(t *testing.T) {
	const fresh = "---\nname: kuso\n---\nThis skill is current to **v0.54.0**.\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/skills/kuso/SKILL.md"):
			_, _ = w.Write([]byte(fresh))
		case strings.HasSuffix(r.URL.Path, "/skills/kuso/FILES"):
			_, _ = w.Write([]byte("SKILL.md\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	origBase, origVer := skillBase, cliVersion
	t.Cleanup(func() { skillBase, cliVersion = origBase, origVer })
	skillBase = srv.URL
	cliVersion = func() string { return "v0.54.0" }
	t.Setenv("HOME", t.TempDir())

	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	stampedOld := filepath.Join(repo, ".claude", "skills", "kuso")
	writeSkill(t, stampedOld, "---\nname: kuso\n---\nold\n", "ref: v0.44.0\n")
	notKuso := filepath.Join(repo, ".cursor", "skills", "kuso")
	const other = "---\nname: something-else\n---\nThis skill is current to **v0.10.0**.\n"
	writeSkill(t, notKuso, other, "ref: v0.10.0\n")
	current := filepath.Join(repo, ".agents", "skills", "kuso")
	writeSkill(t, current, "---\nname: kuso\n---\nmine\n", "ref: v0.54.0\n")

	// One install.sh wrote from main long ago, recorded by setup agent: no
	// release ref in its stamp, only SKILL.md's version line.
	recordedOld := filepath.Join(t.TempDir(), ".claude", "skills", "kuso")
	writeSkill(t, recordedOld, "---\nname: kuso\n---\nThis skill is current to **v0.30.0**.\n", "ref: main\n")
	gone := filepath.Join(t.TempDir(), "gone")
	for _, d := range []string{recordedOld, gone} {
		if err := recordSkillDir(d); err != nil {
			t.Fatal(err)
		}
	}

	t.Chdir(filepath.Join(repo))
	got := map[string]skillOutcome{}
	for _, o := range refreshSkills(false) {
		got[o.dir] = o
	}
	if len(got) != 2 || !got[stampedOld].refreshed || got[stampedOld].from != "v0.44.0" || !got[recordedOld].refreshed || got[recordedOld].from != "v0.30.0" {
		t.Fatalf("outcomes = %+v", got)
	}
	for _, d := range []string{stampedOld, recordedOld} {
		if b, _ := os.ReadFile(filepath.Join(d, "SKILL.md")); string(b) != fresh {
			t.Errorf("%s not refreshed: %q", d, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(notKuso, "SKILL.md")); string(b) != other {
		t.Errorf("a non-kuso SKILL.md was rewritten: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(current, "SKILL.md")); string(b) != "---\nname: kuso\n---\nmine\n" {
		t.Errorf("a current copy was rewritten: %q", b)
	}
	if dirs := recordedSkillDirs(); len(dirs) != 1 || dirs[0] != recordedOld {
		t.Errorf("recorded dirs = %v, want only %s", dirs, recordedOld)
	}
}
