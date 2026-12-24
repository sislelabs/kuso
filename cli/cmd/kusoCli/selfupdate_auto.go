package kusoCli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

// The CLI keeps itself current: at most once a day a normal command starts
// `kuso self-update --auto` in the background, which updates the binary and
// then refreshes old copies of the kuso skill. What it did is written to
// ~/.kuso/self-update.json and said on stderr by the next command, since
// the background run has no terminal of its own.

const (
	autoUpdateEvery = 24 * time.Hour
	// A lock older than this belongs to an updater that died.
	updateLockStale = time.Hour
	lockedEnv       = "KUSO_SELF_UPDATE_LOCKED"
)

var autoUpdateSkip = map[string]bool{
	"self-update": true, "version": true, "completion": true, "help": true,
	"__complete": true, "__completeNoDesc": true,
}

type autoState struct {
	CheckedAt time.Time `json:"checkedAt"`
	// Updating is the version the background run is installing.
	Updating string `json:"updating,omitempty"`
	Updated  *struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"updated,omitempty"`
	Failed string      `json:"failed,omitempty"`
	Skills []skillNote `json:"skills,omitempty"`
	// Nag is said once a day while this binary can't update itself.
	Nag        string    `json:"nag,omitempty"`
	NagShownAt time.Time `json:"nagShownAt,omitzero"`
}

type skillNote struct {
	Dir   string `json:"dir"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	Error string `json:"error,omitempty"`
}

func (s *autoState) notes() []string {
	var out []string
	if s.Updated != nil {
		out = append(out, fmt.Sprintf("kuso: updated %s → %s", s.Updated.From, s.Updated.To))
	}
	if s.Failed != "" {
		out = append(out, "kuso: the background CLI update failed: "+s.Failed+" (run 'kuso self-update' to retry)")
	}
	for _, n := range s.Skills {
		if n.Error != "" {
			out = append(out, fmt.Sprintf("kuso: couldn't refresh the kuso skill in %s: %s", n.Dir, n.Error))
			continue
		}
		out = append(out, fmt.Sprintf("kuso: refreshed the kuso skill in %s (%s → %s); commit it if it's tracked", n.Dir, n.From, n.To))
	}
	return out
}

func (s *autoState) nagDue(now time.Time) bool {
	return s.Nag != "" && now.Sub(s.NagShownAt) >= autoUpdateEvery
}

func kusoDir() string {
	h := homeDir()
	if h == "" {
		return ""
	}
	return filepath.Join(h, ".kuso")
}

func loadAutoState(dir string) autoState {
	var st autoState
	if b, err := os.ReadFile(filepath.Join(dir, "self-update.json")); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func saveAutoState(dir string, st autoState) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".self-update.*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "self-update.json"))
}

// autoUpdateOff says why this run doesn't update in the background; ""
// when it does.
func autoUpdateOff(args []string) string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUSO_AUTO_UPDATE"))) {
	case "0", "false", "off", "no":
		return "KUSO_AUTO_UPDATE=0"
	}
	if ci := strings.ToLower(strings.TrimSpace(os.Getenv("CI"))); ci != "" && ci != "0" && ci != "false" {
		return "CI"
	}
	if on, set := autoUpdateSetting(defaultConfigPath()); set && !on {
		return "autoUpdate: false"
	}
	if !cliIsRelease() {
		return "dev build"
	}
	if len(args) == 0 {
		return "help"
	}
	first := ""
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return "help"
		}
		if first == "" && !strings.HasPrefix(a, "-") {
			first = a
		}
	}
	// cobra adds help and completion only once it runs, so Find can't see them.
	if autoUpdateSkip[first] {
		return first
	}
	if target, _, err := rootCmd.Find(args); err == nil && autoUpdateSkip[target.Name()] {
		return target.Name()
	}
	return ""
}

// autoUpdateSetting reads autoUpdate from ~/.kuso/kuso.yaml.
func autoUpdateSetting(path string) (on, set bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	var doc struct {
		AutoUpdate *bool `yaml:"autoUpdate"`
	}
	if yaml.Unmarshal(raw, &doc) != nil || doc.AutoUpdate == nil {
		return false, false
	}
	return *doc.AutoUpdate, true
}

// autoUpdateHook runs before every command: it says what the last
// background run did, and starts the next one when a day has passed.
// It never writes to stdout, and says nothing under -o json.
func autoUpdateHook(args []string, stderr io.Writer, now time.Time) {
	if autoUpdateOff(args) != "" {
		return
	}
	dir := kusoDir()
	if dir == "" {
		return
	}
	quiet := wantsJSON(nil, args)
	st := loadAutoState(dir)
	due := now.Sub(st.CheckedAt) >= autoUpdateEvery || st.CheckedAt.After(now.Add(time.Hour))
	if !due && (quiet || (len(st.notes()) == 0 && !st.nagDue(now))) {
		return
	}
	unlock, ok := tryUpdateLock(dir, now)
	if !ok {
		if !quiet && st.Updating != "" {
			fmt.Fprintf(stderr, "kuso: updating the CLI to %s in the background (KUSO_AUTO_UPDATE=0 to turn off)\n", st.Updating)
		}
		return
	}
	st = loadAutoState(dir)
	if !quiet {
		for _, n := range st.notes() {
			fmt.Fprintln(stderr, n)
		}
		st.Updated, st.Failed, st.Skills = nil, "", nil
		if st.nagDue(now) {
			fmt.Fprintln(stderr, st.Nag)
			st.NagShownAt = now
		}
	}
	if due {
		st.CheckedAt = now
	}
	if err := saveAutoState(dir, st); err != nil || !due {
		unlock()
		return
	}
	if err := spawnUpdater(dir); err != nil {
		unlock()
	}
}

// spawnUpdater starts `kuso self-update --auto` detached from this run,
// handing it the lock. Tests swap it.
var spawnUpdater = func(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(dir, "self-update.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "self-update", "--auto")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Env = append(os.Environ(), lockedEnv+"=1")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// The lock is the updater's now: it outlives this command.
	_ = os.WriteFile(filepath.Join(dir, "self-update.lock"), lockBody(cmd.Process.Pid, time.Now()), 0o600)
	return cmd.Process.Release()
}

func lockBody(pid int, now time.Time) []byte {
	return fmt.Appendf(nil, "%d %s\n", pid, now.UTC().Format(time.RFC3339))
}

// lockHolderGone reports whether the process that wrote the lock has exited,
// e.g. on Ctrl-C.
func lockHolderGone(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	pid := 0
	if _, err := fmt.Sscan(string(b), &pid); err != nil || pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return true // Windows says so here, the others on the signal.
	}
	defer func() { _ = p.Release() }()
	return runtime.GOOS != "windows" && errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

// tryUpdateLock takes ~/.kuso/self-update.lock, so two commands started at
// once don't both start an updater. ok is false while someone else has it.
func tryUpdateLock(dir string, now time.Time) (unlock func(), ok bool) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false
	}
	path := filepath.Join(dir, "self-update.lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(lockBody(os.Getpid(), now))
			_ = f.Close()
			return func() { _ = os.Remove(path) }, true
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false
		}
		st, err := os.Stat(path)
		if err != nil || now.Sub(st.ModTime()) < updateLockStale && !lockHolderGone(path) {
			return nil, false
		}
		_ = os.Remove(path)
	}
	return nil, false
}

// takeUpdateLock is the lock for a self-update run by hand. A run the
// hook started already holds it.
func takeUpdateLock() (func(), error) {
	dir := kusoDir()
	if dir == "" {
		return func() {}, nil
	}
	if os.Getenv(lockedEnv) == "1" {
		return func() { _ = os.Remove(filepath.Join(dir, "self-update.lock")) }, nil
	}
	unlock, ok := tryUpdateLock(dir, time.Now())
	if !ok {
		return nil, fmt.Errorf("another kuso self-update is running (lock %s); try again in a minute", filepath.Join(dir, "self-update.lock"))
	}
	return unlock, nil
}

// runAutoUpdate is `kuso self-update --auto`: the background run. It only
// records what happened; the next command says it.
func runAutoUpdate(ctx context.Context) {
	dir := kusoDir()
	if dir == "" {
		return
	}
	held := os.Getenv(lockedEnv) == "1"
	if !held {
		unlock, ok := tryUpdateLock(dir, time.Now())
		if !ok {
			return
		}
		defer unlock()
	}
	// The skills-only pass runs inside the binary run's lock, which removes it.
	if held && !selfUpdateSkillsOnly {
		defer os.Remove(filepath.Join(dir, "self-update.lock"))
	}
	if selfUpdateSkillsOnly {
		recordSkillNotes(dir, refreshSkills(false))
		return
	}
	res, err := selfUpdate(ctx, updateOptions{auto: true, onTarget: func(v string) {
		st := loadAutoState(dir)
		st.Updating = v
		_ = saveAutoState(dir, st)
	}})
	st := loadAutoState(dir)
	st.Updating = ""
	switch {
	case err != nil:
		st.Failed = err.Error()
	case res.blocked != "":
		st.Nag = fmt.Sprintf("kuso: %s is out (this CLI is %s), but %s; update it with: %s", res.to, res.from, res.reason, res.blocked)
	default:
		st.Nag = ""
		if !res.upToDate {
			st.Updated = &struct {
				From string `json:"from"`
				To   string `json:"to"`
			}{res.from, res.to}
		}
	}
	_ = saveAutoState(dir, st)
	fmt.Println(time.Now().UTC().Format(time.RFC3339), "update:", strings.ReplaceAll(res.message(), "\n", "; "), errString(err))
	if err == nil && !res.upToDate && res.blocked == "" {
		// The new binary refreshes the skills, so they come from its tag.
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, res.path, "self-update", "--skills-only", "--auto")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), lockedEnv+"=1")
		if err := cmd.Run(); err != nil {
			fmt.Println("skills:", err)
		}
		return
	}
	recordSkillNotes(dir, refreshSkills(false))
}

func recordSkillNotes(dir string, outcomes []skillOutcome) {
	st := loadAutoState(dir)
	for _, o := range outcomes {
		switch {
		case o.err != nil:
			st.Skills = append(st.Skills, skillNote{Dir: o.dir, Error: o.err.Error()})
		case o.refreshed:
			st.Skills = append(st.Skills, skillNote{Dir: o.dir, From: o.from, To: o.to})
		}
		fmt.Println("skill:", o.line())
	}
	_ = saveAutoState(dir, st)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return "error: " + strconv.Quote(err.Error())
}
