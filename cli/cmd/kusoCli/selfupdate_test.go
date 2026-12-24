package kusoCli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"kuso/cmd/kusoCli/version"
)

// fakeRelease serves release assets from files keyed "<tag>/<name>" and
// points the CLI at it, as version cur.
func fakeRelease(t *testing.T, cur, latest string, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	origBase, origVer, origRel, origLatest, origServer, origExe := releaseBase, cliVersion, cliIsRelease, version.LatestRelease, version.ServerVersion, executablePath
	t.Cleanup(func() {
		releaseBase, cliVersion, cliIsRelease, version.LatestRelease, version.ServerVersion, executablePath = origBase, origVer, origRel, origLatest, origServer, origExe
	})
	releaseBase = srv.URL
	cliVersion = func() string { return cur }
	cliIsRelease = func() bool { return true }
	version.LatestRelease = func() (string, error) { return latest, nil }
	version.ServerVersion = nil
	t.Setenv("HOME", t.TempDir())

	exe := filepath.Join(t.TempDir(), "kuso")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	executablePath = func() (string, error) { return exe, nil }
	return exe
}

// binaryOf is a binary that says it is release tag.
func binaryOf(tag string) []byte {
	return []byte("#!/bin/sh\necho 'Version: " + tag + "'\n")
}

func signedFiles(t *testing.T, tag string, bin []byte, sign bool) map[string][]byte {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	orig := releaseKey
	t.Cleanup(func() { releaseKey = orig })
	releaseKey = base64.StdEncoding.EncodeToString(pub)
	sum := sha256.Sum256(bin)
	sums := []byte(fmt.Sprintf("%s  other\n%s  %s\n", strings.Repeat("0", 64), hex.EncodeToString(sum[:]), cliAssetName()))
	files := map[string][]byte{tag + "/" + cliAssetName(): bin, tag + "/SHA256SUMS": sums}
	if sign {
		files[tag+"/SHA256SUMS.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)) + "\n")
	}
	return files
}

func TestSelfUpdateVerifiesTheRelease(t *testing.T) {
	for name, c := range map[string]struct {
		tag           string
		contents      string // the release the files are from, when not tag
		sign          bool
		tamper        func(map[string][]byte, string)
		allowUnsigned bool
		auto          bool
		fail          string
		blocked       bool
	}{
		"good signature": {tag: "v0.54.0", sign: true},
		"an older signed release under a new tag": {tag: "v0.59.0", contents: "v0.57.2", sign: true, fail: "are those of v0.57.2"},
		"forged signature": {tag: "v0.54.0", sign: true, tamper: func(f map[string][]byte, tag string) {
			f[tag+"/SHA256SUMS.sig"] = []byte(base64.StdEncoding.EncodeToString(make([]byte, 64)))
		}, fail: "not signed by the kuso release key"},
		"swapped binary":                {tag: "v0.54.0", sign: true, tamper: func(f map[string][]byte, tag string) { f[tag+"/"+cliAssetName()] = []byte("evil") }, fail: "checksum mismatch"},
		"signed release, sig missing":   {tag: "v0.54.0", allowUnsigned: true, fail: "has no SHA256SUMS.sig"},
		"unsigned release, not allowed": {tag: "v0.53.1", fail: "--allow-unsigned"},
		"unsigned release, allowed":     {tag: "v0.53.1", allowUnsigned: true},
		"unsigned release, bad sum":     {tag: "v0.53.1", allowUnsigned: true, tamper: func(f map[string][]byte, tag string) { f[tag+"/"+cliAssetName()] = []byte("evil") }, fail: "checksum mismatch"},
		"auto never installs unsigned":  {tag: "v0.53.1", auto: true, blocked: true},
	} {
		t.Run(name, func(t *testing.T) {
			newBin := binaryOf(c.tag)
			if c.contents != "" {
				newBin = binaryOf(c.contents)
			}
			files := signedFiles(t, c.tag, newBin, c.sign)
			if c.tamper != nil {
				c.tamper(files, c.tag)
			}
			exe := fakeRelease(t, "v0.50.0", c.tag, files)
			res, err := selfUpdate(context.Background(), updateOptions{allowUnsigned: c.allowUnsigned, auto: c.auto})
			got, _ := os.ReadFile(exe)
			if c.fail != "" {
				if err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Fatalf("err = %v, want one saying %q", err, c.fail)
				}
				if string(got) != "old" {
					t.Fatalf("binary replaced despite the failure: %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.blocked {
				if res.blocked == "" || string(got) != "old" {
					t.Fatalf("auto mode installed an unsigned release: %+v, %q", res, got)
				}
				return
			}
			if string(got) != string(newBin) || res.to != c.tag {
				t.Fatalf("binary = %q, result %+v", got, res)
			}
		})
	}
}

func TestSelfUpdateAlsoUpdatesKusoMCPNextToIt(t *testing.T) {
	files := signedFiles(t, "v0.54.0", binaryOf("v0.54.0"), false)
	mcpBin := binaryOf("v0.54.0")
	ms := sha256.Sum256(mcpBin)
	sums := append(files["v0.54.0/SHA256SUMS"], []byte(hex.EncodeToString(ms[:])+"  "+mcpAssetName()+"\n")...)
	_, priv, _ := ed25519.GenerateKey(nil)
	releaseKey = base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	files["v0.54.0/SHA256SUMS"] = sums
	files["v0.54.0/SHA256SUMS.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)))
	files["v0.54.0/"+mcpAssetName()] = mcpBin
	exe := fakeRelease(t, "v0.50.0", "v0.54.0", files)
	mcp := filepath.Join(filepath.Dir(exe), mcpBinaryName())
	if err := os.WriteFile(mcp, []byte("old mcp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := selfUpdate(context.Background(), updateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(mcp); string(got) != string(mcpBin) {
		t.Fatalf("kuso-mcp = %q", got)
	}
}

func TestUpdateTargetNeverDowngrades(t *testing.T) {
	fakeRelease(t, "v0.50.0", "v0.40.0", nil)
	if got, err := updateTarget("v0.50.0", ""); err != nil || got != "" {
		t.Fatalf("older latest: target %q, %v", got, err)
	}
	version.ServerVersion = func() (string, error) { return "v0.49.0 (https://kuso.example)", nil }
	if got, _ := updateTarget("v0.50.0", ""); got != "" {
		t.Fatalf("older server: target %q", got)
	}
	version.ServerVersion = func() (string, error) { return "v0.52.0 (https://kuso.example)", nil }
	if got, _ := updateTarget("v0.50.0", ""); got != "v0.52.0" {
		t.Fatalf("newer server: target %q, want the server's v0.52.0", got)
	}
	version.LatestRelease = func() (string, error) { return "v0.55.0", nil }
	version.ServerVersion = func() (string, error) { return "v0.50.0 (https://kuso.example)", nil }
	if got, _ := updateTarget("v0.50.0", ""); got != "" {
		t.Fatalf("server not newer: target %q, want none (never pass the server)", got)
	}
	version.ServerVersion = func() (string, error) { return "", errors.New("connection refused") }
	if got, err := updateTarget("v0.50.0", ""); got != "" || err == nil {
		t.Fatalf("server unreachable: target %q, %v; want no update and an error", got, err)
	}
	version.ServerVersion = nil
	if got, _ := updateTarget("v0.50.0", ""); got != "v0.55.0" {
		t.Fatalf("no instance: target %q, want latest v0.55.0", got)
	}
	version.ServerVersion = func() (string, error) { return "", errNotLoggedIn }
	if got, err := updateTarget("v0.50.0", ""); got != "v0.55.0" || err != nil {
		t.Fatalf("not logged in: target %q, %v, want latest v0.55.0", got, err)
	}
	if semverNewer("v0.9.0", "v0.10.0") || !semverNewer("v0.10.0", "v0.9.0") {
		t.Fatal("semverNewer compares as strings")
	}
}

func TestDevBuildIsNotUpdated(t *testing.T) {
	exe := fakeRelease(t, "v0.53.1", "v0.60.0", nil)
	cliIsRelease = func() bool { return false }
	t.Setenv("CI", "")
	if _, err := selfUpdate(context.Background(), updateOptions{}); err == nil || !strings.Contains(err.Error(), "dev build") {
		t.Fatalf("err = %v", err)
	}
	if autoUpdateOff([]string{"get", "projects"}) != "dev build" {
		t.Fatal("auto update runs on a dev build")
	}
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Fatal("dev build replaced")
	}
}

func TestReplaceFileIsAtomic(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "kuso")
	if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(dest, []byte("new"), nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	st, _ := os.Stat(dest)
	if string(got) != "new" || st.Mode().Perm() != 0o755 {
		t.Fatalf("dest = %q mode %v", got, st.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}

func TestUnwritableDirSaysWhatToRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "kuso")
	_ = os.WriteFile(exe, []byte("old"), 0o755)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if cmd, _ := replaceBlocked(exe, "v0.54.0"); cmd != "sudo "+exe+" self-update --version v0.54.0" {
		t.Fatalf("cmd = %q", cmd)
	}
	if cmd, _ := replaceBlocked("/opt/homebrew/Cellar/kuso/0.50.0/bin/kuso", "v0.54.0"); cmd != "brew upgrade kuso" {
		t.Fatalf("homebrew cmd = %q", cmd)
	}
}

func autoTestEnv(t *testing.T) (dir string, spawns *int) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CI", "")
	t.Setenv("KUSO_AUTO_UPDATE", "")
	origRel, origSpawn := cliIsRelease, spawnUpdater
	t.Cleanup(func() { cliIsRelease, spawnUpdater = origRel, origSpawn })
	cliIsRelease = func() bool { return true }
	n := 0
	spawnUpdater = func(string) error { n++; return nil }
	return kusoDir(), &n
}

func TestAutoUpdateRunsOnceADay(t *testing.T) {
	dir, spawns := autoTestEnv(t)
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	args := []string{"status", "shop"}
	var errOut bytes.Buffer
	autoUpdateHook(args, &errOut, now)
	if *spawns != 1 {
		t.Fatalf("first run: %d spawns", *spawns)
	}
	// The spawned updater holds the lock until it finishes.
	autoUpdateHook(args, &errOut, now.Add(time.Minute))
	_ = os.Remove(filepath.Join(dir, "self-update.lock"))
	autoUpdateHook(args, &errOut, now.Add(23*time.Hour))
	if *spawns != 1 {
		t.Fatalf("within a day: %d spawns", *spawns)
	}
	autoUpdateHook(args, &errOut, now.Add(25*time.Hour))
	if *spawns != 2 {
		t.Fatalf("a day later: %d spawns", *spawns)
	}
	if errOut.Len() != 0 {
		t.Fatalf("said %q with nothing to report", errOut.String())
	}

	for _, off := range [][2]string{{"KUSO_AUTO_UPDATE", "0"}, {"CI", "true"}} {
		t.Run(off[0], func(t *testing.T) {
			t.Setenv(off[0], off[1])
			if autoUpdateOff(args) == "" {
				t.Fatalf("%s=%s doesn't turn it off", off[0], off[1])
			}
		})
	}
	for _, a := range [][]string{{"self-update"}, {"version"}, {"completion", "zsh"}, {"help"}, {"status", "--help"}, {}} {
		if autoUpdateOff(a) == "" {
			t.Errorf("runs for %q", a)
		}
	}
	if err := os.WriteFile(defaultConfigPath(), []byte("autoUpdate: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if autoUpdateOff(args) != "autoUpdate: false" {
		t.Fatal("autoUpdate: false in kuso.yaml doesn't turn it off")
	}
}

func TestAutoUpdateLockStopsASecondUpdater(t *testing.T) {
	dir, spawns := autoTestEnv(t)
	now := time.Now()
	unlock, ok := tryUpdateLock(dir, now)
	if !ok {
		t.Fatal("couldn't take a free lock")
	}
	if _, ok := tryUpdateLock(dir, now); ok {
		t.Fatal("took a held lock")
	}
	autoUpdateHook([]string{"status"}, &bytes.Buffer{}, now)
	if *spawns != 0 {
		t.Fatal("started an updater while another holds the lock")
	}
	unlock()

	// A lock left by an updater that died doesn't block forever.
	lock := filepath.Join(dir, "self-update.lock")
	_ = os.WriteFile(lock, []byte("1 old"), 0o600)
	old := now.Add(-2 * updateLockStale)
	_ = os.Chtimes(lock, old, old)
	autoUpdateHook([]string{"status"}, &bytes.Buffer{}, now)
	if *spawns != 1 {
		t.Fatal("a stale lock blocked the updater")
	}

	// Nor does a fresh one whose updater was interrupted.
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Skip("no true")
	}
	_ = os.WriteFile(lock, lockBody(dead.Process.Pid, now), 0o600)
	if _, ok := tryUpdateLock(dir, now); !ok {
		t.Fatal("a lock whose holder is gone still blocks")
	}
}

func TestAutoUpdateReportsOnStderrOnlyAndNeverUnderJSON(t *testing.T) {
	dir, _ := autoTestEnv(t)
	now := time.Now()
	st := autoState{CheckedAt: now, Failed: "boom"}
	st.Skills = []skillNote{{Dir: "/r/.claude/skills/kuso", From: "v0.44.0", To: "v0.54.0"}}
	if err := saveAutoState(dir, st); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, _ := grabOutput(func() error {
		autoUpdateHook([]string{"get", "projects", "-o", "json"}, os.Stderr, now)
		return nil
	})
	if stdout != "" || stderr != "" {
		t.Fatalf("under -o json: stdout %q stderr %q", stdout, stderr)
	}
	stdout, stderr, _ = grabOutput(func() error {
		autoUpdateHook([]string{"get", "projects"}, os.Stderr, now)
		return nil
	})
	if stdout != "" {
		t.Fatalf("wrote to stdout: %q", stdout)
	}
	for _, want := range []string{"background CLI update failed: boom", "refreshed the kuso skill in /r/.claude/skills/kuso (v0.44.0 → v0.54.0)"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q lacks %q", stderr, want)
		}
	}
	_, stderr, _ = grabOutput(func() error {
		autoUpdateHook([]string{"get", "projects"}, os.Stderr, now)
		return nil
	})
	if stderr != "" {
		t.Fatalf("said it twice: %q", stderr)
	}
}

func TestInstallerAndCLIAgreeOnSigning(t *testing.T) {
	raw, err := os.ReadFile("../../../hack/install-cli.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`RELEASE_PUBKEY="`+strings.TrimSpace(releaseKey)+`"`)) {
		t.Error("hack/install-cli.sh RELEASE_PUBKEY differs from cli/cmd/kusoCli/releasekey.pub")
	}
	m := regexp.MustCompile(`LAST_UNSIGNED="([0-9.]+)"`).FindSubmatch(raw)
	if m == nil || "v"+string(m[1]) != lastUnsignedRelease {
		t.Errorf("install-cli.sh LAST_UNSIGNED = %q, the CLI's lastUnsignedRelease = %s", m, lastUnsignedRelease)
	}
}

func TestSavingInstancesKeepsAutoUpdateOff(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := defaultConfigPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte("autoUpdate: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origList, origName, origCur := instanceList, currentInstanceName, currentInstance
	t.Cleanup(func() { instanceList, currentInstanceName, currentInstance = origList, origName, origCur })
	instanceList = map[string]Instance{"k": {Name: "k", ApiUrl: "https://k.example"}}
	currentInstanceName, currentInstance = "k", Instance{}
	if err := saveInstances(); err != nil {
		t.Fatal(err)
	}
	if on, set := autoUpdateSetting(path); !set || on {
		b, _ := os.ReadFile(path)
		t.Fatalf("kuso login dropped autoUpdate: false:\n%s", b)
	}
}
