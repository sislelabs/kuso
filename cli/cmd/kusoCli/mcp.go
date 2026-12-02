package kusoCli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
)

// releaseKey is the Ed25519 key SHA256SUMS is signed with: a copy of
// server-go/internal/updater/releasekey.pub (a test pins them together).
//
//go:embed releasekey.pub
var releaseKey string

// releaseBase is where release assets are downloaded from; tests swap it.
var releaseBase = "https://github.com/sislelabs/kuso/releases/download"

const maxMCPBinary = 200 << 20

var (
	mcpReadOnly bool
	mcpHTTPAddr string
	mcpForce    bool
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Run the kuso MCP server (installs it on first use)",
	Long: `Runs kuso-mcp with this CLI's instance and login, over stdio: point an MCP
client at 'kuso mcp'. A kuso-mcp next to the CLI or on PATH is used;
otherwise the one of this CLI's release is downloaded to ~/.kuso/bin after
its signed checksum is verified.

The instance also serves the same tools at <instance>/mcp, which needs no
local binary: 'kuso mcp config' prints the client config. Run at a terminal
instead of by a client, 'kuso mcp' prints it too.

--agent runs it as an agent 'kuso setup agent' set up: on that agent's own
token, with its changes recorded as one agent session.

--read-only refuses every tool that changes anything. --http serves
streamable HTTP at /mcp instead of stdio; every caller must then send its own
kuso API token as a bearer token, and this CLI's login is not used.`,
	Example: `  claude mcp add kuso -- kuso mcp --read-only
  kuso mcp config
  kuso mcp --http 127.0.0.1:8765
  kuso mcp install`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if mcpHTTPAddr == "" && mcpAtTerminal() {
			mcpConfigReadOnly = mcpReadOnly
			return mcpConfigCmd.RunE(cmd, nil)
		}
		bin, err := findMCP(cmd.Context())
		if err != nil {
			return err
		}
		url := strings.TrimRight(resolveAPIURL(), "/")
		var agent *agentRecord
		if mcpAgent != "" {
			if agent, err = loadAgent(mcpAgent); err != nil {
				return err
			}
			renewAgent(agent)
			url = agent.URL
		}
		if url == "" {
			return fmt.Errorf("no instance configured; run 'kuso login' first, or set KUSO_URL")
		}
		args := []string{}
		env := withoutEnv(os.Environ(), "KUSO_URL", "KUSO_API_URL", "KUSO_TOKEN", "KUSO_AGENT")
		env = append(env, "KUSO_URL="+url)
		if agent != nil {
			// kuso-mcp re-reads this agent's file when its token is renewed.
			env = append(env, "KUSO_AGENT="+mcpAgent)
			if os.Getenv("KUSO_SESSION") == "" {
				env = append(env, "KUSO_SESSION="+agentSession(agent.Client))
			}
		}
		if mcpReadOnly {
			args = append(args, "--read-only")
		}
		if mcpHTTPAddr != "" {
			args = append(args, "--http", mcpHTTPAddr)
		} else {
			token := resolveToken()
			if agent != nil {
				token = agent.Token
			}
			if token == "" {
				return fmt.Errorf("not logged in to %s; run 'kuso login' first, or set KUSO_TOKEN", url)
			}
			env = append(env, "KUSO_TOKEN="+token)
		}
		return execMCP(bin, args, env)
	},
}

var mcpInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Download the kuso-mcp of this CLI's release to ~/.kuso/bin",
	Example: `  kuso mcp install
  kuso mcp install --force`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		dest, err := managedMCPPath()
		if err != nil {
			return err
		}
		if !mcpForce && mcpVersion(dest) == version.GetVersion() {
			fmt.Printf("kuso-mcp %s is already installed at %s\n", version.GetVersion(), dest)
			return nil
		}
		if err := installMCP(cmd.Context(), dest); err != nil {
			return err
		}
		fmt.Printf("kuso-mcp %s installed at %s\n", version.GetVersion(), dest)
		return nil
	},
}

func mcpBinaryName() string {
	if runtime.GOOS == "windows" {
		return "kuso-mcp.exe"
	}
	return "kuso-mcp"
}

func managedMCPPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w", err)
	}
	return filepath.Join(home, ".kuso", "bin", mcpBinaryName()), nil
}

// findMCP picks the kuso-mcp to run, installing it when there is none.
// Everything it says goes to stderr: stdout is the MCP stream.
func findMCP(ctx context.Context) (string, error) {
	if self, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(self); err == nil {
			self = real
		}
		sibling := filepath.Join(filepath.Dir(self), mcpBinaryName())
		if st, err := os.Stat(sibling); err == nil && st.Mode().IsRegular() {
			return warnMCPVersion(sibling), nil
		}
	}
	if p, err := exec.LookPath(mcpBinaryName()); err == nil {
		return warnMCPVersion(p), nil
	}
	dest, err := managedMCPPath()
	if err != nil {
		return "", err
	}
	if mcpVersion(dest) == version.GetVersion() {
		return dest, nil
	}
	fmt.Fprintf(os.Stderr, "installing kuso-mcp %s\n", version.GetVersion())
	if err := installMCP(ctx, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func warnMCPVersion(bin string) string {
	if v := mcpVersion(bin); v != version.GetVersion() {
		fmt.Fprintf(os.Stderr, "note: %s is %s, this CLI is %s\n", bin, orDash(v), version.GetVersion())
	}
	return bin
}

// mcpVersion asks a kuso-mcp binary for its version; "" when it can't say.
func mcpVersion(bin string) string {
	if _, err := os.Stat(bin); err != nil {
		return ""
	}
	// macOS checks a binary the first time it runs, which takes seconds on a
	// busy machine.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func withoutEnv(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
next:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// installMCP downloads this release's kuso-mcp, checks it against the
// signed SHA256SUMS and moves it into place.
func installMCP(ctx context.Context, dest string) error {
	ver := version.GetVersion()
	asset := fmt.Sprintf("kuso-mcp-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	sums, err := releaseAsset(ctx, ver, "SHA256SUMS", 1<<20)
	if err != nil {
		return err
	}
	sig, err := releaseAsset(ctx, ver, "SHA256SUMS.sig", 1<<10)
	if err != nil {
		return err
	}
	if err := verifyReleaseSig(releaseKey, sums, sig); err != nil {
		return fmt.Errorf("SHA256SUMS of %s: %w", ver, err)
	}
	want := sumFor(sums, asset)
	if want == "" {
		return fmt.Errorf("release %s has no %s; build it from source: cd mcp && go build -o kuso-mcp .", ver, asset)
	}
	bin, err := releaseAsset(ctx, ver, asset, maxMCPBinary)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(bin)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("checksum mismatch for %s: got %s, SHA256SUMS says %s", asset, got, want)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dest), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".kuso-mcp-*")
	if err != nil {
		return fmt.Errorf("write kuso-mcp: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(bin); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write kuso-mcp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write kuso-mcp: %w", err)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return fmt.Errorf("write kuso-mcp: %w", err)
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return fmt.Errorf("write kuso-mcp: %w", err)
	}
	return nil
}

func releaseAsset(ctx context.Context, ver, name string, limit int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	url := releaseBase + "/" + ver + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d (release %s may predate kuso-mcp assets; build it from source: cd mcp && go build -o kuso-mcp .)", url, resp.StatusCode, ver)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d bytes", name, limit)
	}
	return b, nil
}

// verifyReleaseSig checks a base64 Ed25519 signature made by the release
// key (hack/release.sh signs SHA256SUMS like release.json).
func verifyReleaseSig(key string, msg, sig []byte) error {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("the embedded release key is invalid")
	}
	raw, err := base64.StdEncoding.DecodeString(string(bytes.Join(bytes.Fields(sig), nil)))
	if err != nil || len(raw) != ed25519.SignatureSize || !ed25519.Verify(pub, msg, raw) {
		return fmt.Errorf("bad signature, refusing to install")
	}
	return nil
}

func sumFor(sums []byte, asset string) string {
	for _, ln := range strings.Split(string(sums), "\n") {
		f := strings.Fields(ln)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == asset {
			return f[0]
		}
	}
	return ""
}

func init() {
	rootCmd.AddCommand(mcpCmd)
	mcpCmd.AddCommand(mcpInstallCmd)
	mcpCmd.Flags().BoolVar(&mcpReadOnly, "read-only", false, "refuse every tool that changes anything")
	mcpCmd.Flags().StringVar(&mcpHTTPAddr, "http", "", "serve streamable HTTP at this `address` instead of stdio; callers send their own kuso token")
	mcpCmd.Flags().StringVar(&mcpAgent, "agent", "", "run as this agent from kuso setup agent, on its own token")
	mcpInstallCmd.Flags().BoolVar(&mcpForce, "force", false, "reinstall even when this version is there")
}
