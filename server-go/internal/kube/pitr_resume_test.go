package kube

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// shellFunc cuts one function out of a script.
func shellFunc(t *testing.T, script, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?ms)^` + name + `\(\) \{.*?^\}`).FindString(script)
	if m == "" {
		t.Fatalf("no function %s", name)
	}
	return m
}

// D7: the newest archived segment vanishing from the bucket leaves no hole in
// the listing. The archiver must still mark the generation broken at once,
// because its window promises a time that can't be restored.
func TestPITRResume_NewestSegmentGone(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "files")
	arch, err := os.ReadFile(filepath.Join(dir, "pitr-archive.sh"))
	if err != nil {
		t.Fatal(err)
	}
	lib, err := os.ReadFile(filepath.Join(dir, "pitr-lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	seg := func(n string) string { return "0000000100000000000000" + n }
	for name, c := range map[string]struct {
		remote  []string
		spooled string
		want    string
	}{
		"whole":               {[]string{"01", "02", "03"}, "", "resumed " + seg("03")},
		"newest gone":         {[]string{"01", "02"}, "", "broken " + seg("03") + "\nnew archived segment " + seg("03") + " is missing"},
		"two newest gone":     {[]string{"01"}, "", "broken " + seg("02") + "\nnew archived segment " + seg("02") + " is missing"},
		"newest still local":  {[]string{"01", "02"}, "03", "resumed " + seg("02")},
		"archived after mark": {[]string{"01", "02", "03", "04"}, "", "resumed " + seg("04")},
		"hole":                {[]string{"01", "03"}, "", "broken " + seg("02") + "\nnew archived segment " + seg("02") + " is missing"},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			if err := os.Mkdir(filepath.Join(work, "wal"), 0o755); err != nil {
				t.Fatal(err)
			}
			if c.spooled != "" {
				if err := os.WriteFile(filepath.Join(work, "wal", seg(c.spooled)), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var remote []string
			for _, r := range c.remote {
				remote = append(remote, seg(r))
			}
			script := `
WORK=` + work + ` WAL_DIR=` + work + `/wal PITR_PREFIX=p SEGSIZE=16777216 OWNER_UID=u CUR_SYSID=s CUR_TLI=1 MOVED=0 GEN="" LAST_SEG=""
s3_get() { case "$1" in
  */current.json) echo '{"gen":"g","addonUID":"u","sysid":"s","timeline":1}' > "$2" ;;
  */watermark.json) echo '{"time":"t","wal":"` + seg("03") + `"}' > "$2" ;;
  *) return 2 ;; esac; }
remote_segs() { printf '%s\n' ` + strings.Join(remote, " ") + `; }
remote_bases() { echo 20260101T000000Z; }
still_missing() { return 0; }
stamp_iso() { echo 2026-01-01T00:00:00Z; }
mark_broken() { echo "broken $2"; }
new_generation() { echo "new $1"; GEN=new; }
log() { :; }
` + shellFunc(t, string(lib), "next_seg") + "\n" + shellFunc(t, string(arch), "contiguous_end") + "\n" + shellFunc(t, string(arch), "resume_generation") + `
resume_generation
if [ "${GEN}" = g ]; then echo "resumed ${LAST_SEG}"; fi
`
			for _, f := range []string{"jstr", "jnum", "is_seg"} {
				src := string(lib)
				if !strings.Contains(src, "\n"+f+"() {") {
					src = string(arch)
				}
				script = oneLineFunc(t, src, f) + "\n" + script
			}
			out, err := exec.Command(bash, "-c", script).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

func oneLineFunc(t *testing.T, script, name string) string {
	t.Helper()
	if m := regexp.MustCompile(`(?m)^` + name + `\(\) \{.*\}$`).FindString(script); m != "" {
		return m
	}
	return shellFunc(t, script, name)
}
