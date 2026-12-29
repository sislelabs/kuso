package kube

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// D6-1: closing the WAL segment at every mark kept an idle database at one
// new 16 MB segment a minute (the close itself is WAL the server follows up
// on), all of which a restore stages. The archiver closes a segment only
// after a write transaction, and an idle mark still moves the watermark.
func TestPITRMark_IdleDatabaseClosesNoSegment(t *testing.T) {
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
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "marks"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The database: rq answers from these files. A close moves the insert
	// position into the next segment, past the standby snapshot the server
	// writes after it.
	script := `
WORK=` + work + ` MARKS=` + work + `/marks TLI=1 SEGSIZE=16777216 LAST_SEG="" LAST_MARK="" MARK_MARGIN="2 seconds" TIMEFMT=x
IDLE_SNAP=""; IDLE_SEG=""; IDLE_POS=0
echo 0/1000100 > "${WORK}/lsn"; echo 100:100: > "${WORK}/snap"; echo 100:100: > "${WORK}/snap-at-close"; : > "${WORK}/closes"
n=0
rq() { case "$*" in
  *pg_switch_wal*)
    echo x >> "${WORK}/closes"
    lsn=$(cat "${WORK}/lsn"); pos=$(lsn_pos "${lsn}"); seg=$(( pos / SEGSIZE ))
    printf '%s\n%s\n%s\n' "$(cat "${WORK}/snap-at-close")" "$(seg_containing 1 "${lsn}" "${SEGSIZE}")" "$(printf '0/%X' $(( (seg + 1) * SEGSIZE + 40 )))"
    printf '0/%X\n' $(( (seg + 1) * SEGSIZE + 96 )) > "${WORK}/lsn" ;;
  *) printf '2026-01-01T00:00:%02d.000000Z\n%s\n%s\n' "${n}" "$(cat "${WORK}/lsn")" "$(cat "${WORK}/snap")" ;;
esac; }
new_generation() { echo "new generation: $1"; }
log() { :; }
mark() { n=$(( n + 1 )); take_mark || echo "take_mark failed"; echo "${PENDING_C} $(wc -l < "${WORK}/closes" | tr -d ' ')"; }
` + shellFunc(t, string(lib), "seg_of_lsn") + "\n" + shellFunc(t, string(lib), "lsn_pos") + "\n" + shellFunc(t, string(lib), "seg_containing") + "\n" +
		oneLineFunc(t, string(lib), "is_seg") + "\n" + shellFunc(t, string(arch), "take_mark") + "\n" + shellFunc(t, string(arch), "close_segment") + `
mark; mark; mark; mark
echo 101:101: > "${WORK}/snap"; echo 101:101: > "${WORK}/snap-at-close"
mark; mark
echo 102:102: > "${WORK}/snap"; echo 102:103:102 > "${WORK}/snap-at-close"
mark; mark
echo 102:102: > "${WORK}/snap-at-close"
mark
LAST_SEG=000000010000000000000009
mark
`
	out, err := exec.Command(bash, "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	seg := func(n string) string { return "0000000100000000000000" + n }
	want := strings.Join([]string{
		seg("01") + " 1", // first mark: closes the open segment
		seg("01") + " 1", // idle: the standby snapshot after the close is no write
		seg("01") + " 1",
		seg("01") + " 1",
		seg("02") + " 2", // a write: closed
		seg("02") + " 2",
		seg("03") + " 3", // a write still in flight when it was closed
		seg("04") + " 4", // so the next mark can't call it idle
		seg("05") + " 5", // closed with nothing in flight
		seg("09") + " 5", // idle, after a base backup closed segments up to 09
	}, "\n")
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// D6-1: a restore whose volume can't hold the WAL it stages stops before
// downloading it, saying what is missing, instead of "volume is full".
func TestPITRFetch_RefusesWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	fetch, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "files", "pitr-fetch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	for _, c := range []struct {
		freeKB string
		sizes  string
		want   string
	}{
		{"52428800", "", "fits"},
		{"500000", "", "the restore volume is too small"},
		// An object whose name has a newline puts its own line in the listing.
		{"52428800", `x[$(echo${IFS}ran>&2)] B\n`, "a size that is not a number"},
	} {
		script := `
WORK=` + work + ` RST=` + work + ` SEGSIZE=16777216 TARGET=t
printf 'A\nB\n' > "${WORK}/batch"
printf '%b' '104857600 A\n104857600 B\n999999999999 C\n` + c.sizes + `' > "${WORK}/sizes"
df() { printf 'Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/x 1 1 ` + c.freeKB + ` 1%% /\n'; }
die() { echo "$*"; exit 0; }
# The backup image's busybox awk casts %d to a C int.
awk() {
  case "$*" in
    *%d*) local v; v=$(command awk "$@"); if [ "${v}" -gt 2147483647 ]; then v=-2147483648; fi; printf '%s' "${v}" ;;
    *) command awk "$@" ;;
  esac
}
` + shellFunc(t, string(fetch), "room_for_batch") + `
room_for_batch
echo fits
`
		out, err := exec.Command(bash, "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(string(out), c.want) || strings.Contains(string(out), "ran") {
			t.Errorf("free %s KB: got %q, want %q", c.freeKB, out, c.want)
		}
	}
}

// Segment names are hex, and awk compares any that look like numbers as
// floating point: a prune then deleted WAL a base backup still needed, and a
// capped restore staged segments past its cap.
func TestPITRSegmentFilters_CompareNamesAsText(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	lib, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "files", "pitr-lib.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const p = "0000000100000000"
	for _, c := range []struct{ call, in, want string }{
		{"segs_from " + p + "00000003 " + p + "00000003", "00000002 00000003 00000004 00000005", "00000003"},
		{"segs_from " + p + "00000004", "00000003 00000004 00000005", "00000004 00000005"},
		{"segs_before " + p + "000001E5", "000001E4 000001E5 000001E6 00000200 00000201", "000001E4"},
		{"segs_before " + p + "00000005", "00000003 00000004 00000005", "00000003 00000004"},
	} {
		var in strings.Builder
		for _, n := range strings.Fields(c.in) {
			in.WriteString(p + n + "\n")
		}
		cmd := exec.Command(bash, "-c", oneLineFunc(t, string(lib), "segs_from")+"\n"+oneLineFunc(t, string(lib), "segs_before")+"\n"+c.call)
		cmd.Stdin = strings.NewReader(in.String() + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.call, err, out)
		}
		if got := strings.ReplaceAll(strings.Join(strings.Fields(string(out)), " "), p, ""); got != c.want {
			t.Errorf("%s: got %q, want %q", c.call, got, c.want)
		}
	}
}
