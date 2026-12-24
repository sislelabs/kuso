package kusoCli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
)

// lastUnsignedRelease is the newest release whose SHA256SUMS has no
// signature; install-cli.sh's LAST_UNSIGNED says the same (a test pins them).
const lastUnsignedRelease = "v0.53.1"

const maxCLIBinary = 200 << 20

// Swapped by tests: the running CLI's version, and whether it is a release
// build at all.
var (
	cliVersion     = version.GetVersion
	cliIsRelease   = version.IsReleaseBuild
	executablePath = os.Executable
)

var (
	selfUpdateCheck         bool
	selfUpdateVersion       string
	selfUpdateAllowUnsigned bool
	selfUpdateSkillsOnly    bool
	selfUpdateAuto          bool
)

var selfUpdateCmd = &cobra.Command{
	Use:   "self-update",
	Short: "Update this kuso CLI (and kuso-mcp next to it) to a newer release",
	Long: `Downloads a newer kuso CLI release and replaces this binary with it, after
checking the release's SHA256SUMS against the kuso release key and the
binary against SHA256SUMS. A kuso-mcp next to the binary is updated too.

The target is the server's version when you are logged in to an instance
that is newer than this CLI, else the latest GitHub release. It never
downgrades; --version picks a release outright.

The CLI also does this on its own, at most once a day, in the background,
and refreshes the kuso skill in the repos 'kuso setup agent' set up and in
the current repo. KUSO_AUTO_UPDATE=0 (or autoUpdate: false in
~/.kuso/kuso.yaml) turns that off. 'kuso upgrade' upgrades the server.

Releases up to ` + lastUnsignedRelease + ` have no signature: --allow-unsigned installs
one on its SHA256SUMS checksum alone.`,
	Example: `  kuso self-update
  kuso self-update --check
  kuso self-update --version v0.54.0
  kuso self-update --skills-only`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if selfUpdateAuto {
			runAutoUpdate(cmd.Context())
			return nil
		}
		if !selfUpdateCheck {
			unlock, err := takeUpdateLock()
			if err != nil {
				return err
			}
			defer unlock()
		}
		if selfUpdateSkillsOnly {
			return printSkillRefresh(os.Stdout, refreshSkills(true))
		}
		res, err := selfUpdate(cmd.Context(), updateOptions{
			check:         selfUpdateCheck,
			version:       selfUpdateVersion,
			allowUnsigned: selfUpdateAllowUnsigned,
		})
		if err != nil {
			return err
		}
		fmt.Println(res.message())
		if res.blocked != "" && !selfUpdateCheck {
			return &exitError{msg: "this binary can't be replaced in place", code: 1}
		}
		return nil
	},
}

type updateOptions struct {
	check         bool
	version       string
	allowUnsigned bool
	auto          bool
	// onTarget is told the version an update is about to install.
	onTarget func(string)
}

type updateResult struct {
	from, to string
	path     string
	upToDate bool
	checked  bool
	// blocked is the command to run when this binary can't be replaced.
	blocked string
	reason  string
	// mcp is what happened to a kuso-mcp next to the binary.
	mcp string
}

func (r updateResult) message() string {
	switch {
	case r.upToDate:
		return fmt.Sprintf("kuso %s is up to date", r.from)
	case r.blocked != "":
		return fmt.Sprintf("kuso %s is available (this CLI is %s), but %s.\nUpdate it with: %s", r.to, r.from, r.reason, r.blocked)
	case r.checked:
		return fmt.Sprintf("kuso %s is available (this CLI is %s); run: kuso self-update", r.to, r.from)
	}
	s := fmt.Sprintf("kuso updated %s → %s (%s)", r.from, r.to, r.path)
	if r.mcp != "" {
		s += "\n" + r.mcp
	}
	return s
}

func selfUpdate(ctx context.Context, o updateOptions) (updateResult, error) {
	cur := cliVersion()
	res := updateResult{from: cur}
	if o.version == "" && !cliIsRelease() {
		return res, fmt.Errorf("this is a dev build (%s), so it isn't updated; pass --version vX.Y.Z to replace it with a release", cur)
	}
	target, err := updateTarget(cur, o.version)
	if err != nil {
		return res, err
	}
	res.to = target
	if target == "" {
		res.upToDate = true
		return res, nil
	}
	unsigned := !semverNewer(target, lastUnsignedRelease)
	if o.auto && unsigned {
		res.blocked, res.reason = "kuso self-update --version "+target+" --allow-unsigned", target+" predates signed releases"
		return res, nil
	}
	if unsigned && !o.allowUnsigned {
		return res, fmt.Errorf("release %s predates signed releases (%s and older have no SHA256SUMS.sig); pass --allow-unsigned to install it on its SHA256SUMS checksum alone", target, lastUnsignedRelease)
	}
	exe, err := executablePath()
	if err != nil {
		return res, fmt.Errorf("find this binary: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	res.path = exe
	if cmd, reason := replaceBlocked(exe, target); cmd != "" {
		res.blocked, res.reason = cmd, reason
		return res, nil
	}
	if o.check {
		res.checked = true
		return res, nil
	}
	if o.onTarget != nil {
		o.onTarget(target)
	}
	sums, err := verifiedSums(ctx, target, unsigned)
	if err != nil {
		return res, err
	}
	bin, err := verifiedAsset(ctx, target, sums, cliAssetName())
	if err != nil {
		return res, err
	}
	if err := replaceFile(exe, bin, signedAs(target, unsigned, "version")); err != nil {
		return res, fmt.Errorf("replace %s: %w", exe, err)
	}
	res.mcp = updateSiblingMCP(ctx, filepath.Dir(exe), target, sums, unsigned)
	return res, nil
}

// updateTarget is the version to install, "" when this one is current.
func updateTarget(cur, pinned string) (string, error) {
	if pinned != "" {
		if !releaseTagRE.MatchString(pinned) {
			return "", fmt.Errorf("--version %q isn't a release tag like v0.54.0", pinned)
		}
		if pinned == cur {
			return "", nil
		}
		return pinned, nil
	}
	// With an instance, the CLI follows the server's version and never
	// passes it: a newer CLI would offer commands the API doesn't have.
	if version.ServerVersion != nil {
		v, err := version.ServerVersion()
		if errors.Is(err, errNotLoggedIn) {
			return latestTarget(cur)
		}
		if err != nil {
			return "", fmt.Errorf("ask the server its version: %w", err)
		}
		f := strings.Fields(v)
		if len(f) == 0 || !releaseTagRE.MatchString(f[0]) {
			return "", fmt.Errorf("the server reports version %q, which isn't a release tag; pass --version", v)
		}
		if semverNewer(f[0], cur) {
			return f[0], nil
		}
		return "", nil
	}
	return latestTarget(cur)
}

func latestTarget(cur string) (string, error) {
	latest, err := version.LatestRelease()
	if err != nil {
		return "", fmt.Errorf("find the latest release: %w", err)
	}
	if !releaseTagRE.MatchString(latest) {
		return "", fmt.Errorf("find the latest release: GitHub answered %q, which isn't a release tag", latest)
	}
	if !semverNewer(latest, cur) {
		return "", nil
	}
	return latest, nil
}

// replaceBlocked says why exe can't be replaced in place, and what to run
// instead; "" when it can be.
func replaceBlocked(exe, target string) (cmd, reason string) {
	slash := filepath.ToSlash(exe)
	switch {
	case strings.Contains(slash, "/Cellar/") || strings.Contains(slash, "/Caskroom/"):
		return "brew upgrade kuso", "it was installed by Homebrew"
	case strings.HasPrefix(slash, "/nix/store/"):
		return "your Nix profile or flake (nix profile upgrade)", "it lives in the read-only Nix store"
	}
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".kuso-write-test-*")
	if err != nil {
		if runtime.GOOS == "windows" {
			return "kuso self-update --version " + target + " (from an administrator prompt)", dir + " isn't writable"
		}
		return "sudo " + exe + " self-update --version " + target, dir + " isn't writable"
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return "", ""
}

func cliAssetName() string { return assetName("kuso") }
func mcpAssetName() string { return assetName("kuso-mcp") }
func assetName(b string) string {
	n := b + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return n
}

var errReleaseFileMissing = errors.New("not in the release")

// fetchReleaseFile downloads one asset of release ver from releaseBase.
func fetchReleaseFile(ctx context.Context, ver, name string, limit int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	url := releaseBase + "/" + ver + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("download %s: %w", url, errReleaseFileMissing)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d bytes", url, limit)
	}
	return b, nil
}

// verifiedSums is release ver's SHA256SUMS once its signature checks out.
// unsigned (a release up to lastUnsignedRelease, allowed by the caller)
// accepts a missing signature; a signature that is there is still checked.
func verifiedSums(ctx context.Context, ver string, unsigned bool) ([]byte, error) {
	sums, err := fetchReleaseFile(ctx, ver, "SHA256SUMS", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("release %s has no usable SHA256SUMS, refusing to install: %w", ver, err)
	}
	sig, err := fetchReleaseFile(ctx, ver, "SHA256SUMS.sig", 1<<10)
	switch {
	case errors.Is(err, errReleaseFileMissing) && unsigned:
		return sums, nil
	case errors.Is(err, errReleaseFileMissing):
		return nil, fmt.Errorf("release %s has no SHA256SUMS.sig, refusing to install (every release after %s is signed)", ver, lastUnsignedRelease)
	case err != nil:
		return nil, err
	}
	if err := verifyReleaseSig(releaseKey, sums, sig); err != nil {
		return nil, fmt.Errorf("SHA256SUMS of %s is not signed by the kuso release key: %w", ver, err)
	}
	return sums, nil
}

func verifiedAsset(ctx context.Context, ver string, sums []byte, asset string) ([]byte, error) {
	want := sumFor(sums, asset)
	if want == "" {
		return nil, fmt.Errorf("SHA256SUMS of %s has no entry for %s: %w", ver, asset, errReleaseFileMissing)
	}
	bin, err := fetchReleaseFile(ctx, ver, asset, maxCLIBinary)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bin)
	if got := hex.EncodeToString(sum[:]); got != want {
		return nil, fmt.Errorf("checksum mismatch for %s: got %s, SHA256SUMS says %s; refusing to install", asset, got, want)
	}
	return bin, nil
}

var reportedVersionRE = regexp.MustCompile(`v?(\d+\.\d+\.\d+)`)

// signedAs checks that a downloaded binary is release ver. The signed
// SHA256SUMS doesn't name its release, so an older release's files under a
// newer tag pass every other check. An unsigned release proves nothing, so
// it isn't asked; nor may it run before the user runs it.
func signedAs(ver string, unsigned bool, versionArg string) func(string) error {
	if unsigned {
		return nil
	}
	return func(bin string) error {
		home, err := os.MkdirTemp("", "kuso-version-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(home)
		// macOS checks a binary the first time it runs, which takes seconds
		// on a busy machine.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, versionArg)
		// No login: this asks the binary, not the server.
		cmd.Env = append(withoutEnv(os.Environ(), "HOME", "USERPROFILE", "KUSO_TOKEN", "KUSO_URL", "KUSO_API_URL"), "HOME="+home, "USERPROFILE="+home, "KUSO_AUTO_UPDATE=0")
		cmd.Dir = home
		out, err := cmd.Output()
		m := reportedVersionRE.FindSubmatch(out)
		if m == nil {
			return fmt.Errorf("the downloaded binary doesn't say its version (%v); refusing to install it as %s", err, ver)
		}
		if got := "v" + string(m[1]); got != ver {
			return fmt.Errorf("the files of release %s are those of %s; refusing to install", ver, got)
		}
		return nil
	}
}

// updateSiblingMCP updates a kuso-mcp in dir, and says what happened; ""
// when there is none to update.
func updateSiblingMCP(ctx context.Context, dir, ver string, sums []byte, unsigned bool) string {
	p := filepath.Join(dir, mcpBinaryName())
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	bin, err := verifiedAsset(ctx, ver, sums, mcpAssetName())
	if err == nil {
		err = replaceFile(p, bin, signedAs(ver, unsigned, "--version"))
	}
	if err != nil {
		return fmt.Sprintf("warning: kuso-mcp at %s was not updated: %v", p, err)
	}
	return fmt.Sprintf("kuso-mcp updated to %s (%s)", ver, p)
}

// replaceFile swaps dest for data atomically: a temp file in the same
// directory, synced to disk, then renamed over dest. A crash leaves either
// the old binary or the new one, never half of one. check, when given, has to
// accept the temp file first.
func replaceFile(dest string, data []byte, check func(path string) error) error {
	dir := filepath.Dir(dest)
	pattern := "." + filepath.Base(dest) + ".new-*"
	if runtime.GOOS == "windows" {
		pattern += ".exe" // Windows runs nothing without it.
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if check != nil {
		if err := check(tmp); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		// Windows can't rename over a running executable, but it can move one.
		old := dest + ".old"
		_ = os.Remove(old)
		if err := os.Rename(dest, old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// semverNewer reports whether release tag a is newer than b. A version
// that isn't vX.Y.Z is never newer, and nothing is newer than it.
func semverNewer(a, b string) bool {
	x, ok1 := parseSemver(a)
	y, ok2 := parseSemver(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	if !releaseTagRE.MatchString(v) {
		return out, false
	}
	for i, p := range strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3) {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func init() {
	rootCmd.AddCommand(selfUpdateCmd)
	f := selfUpdateCmd.Flags()
	f.BoolVar(&selfUpdateCheck, "check", false, "only say whether an update is available")
	f.StringVar(&selfUpdateVersion, "version", "", "install this release (vX.Y.Z) instead of the newest")
	f.BoolVar(&selfUpdateAllowUnsigned, "allow-unsigned", false, "install a release from before signing ("+lastUnsignedRelease+" and older) on its SHA256SUMS checksum alone")
	f.BoolVar(&selfUpdateSkillsOnly, "skills-only", false, "only refresh the kuso skill in the repos that have an older one")
	f.BoolVar(&selfUpdateAuto, "auto", false, "the background run the CLI starts on its own")
	_ = f.MarkHidden("auto")
}
