package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	sbService, sbEnv, sbImage, sbTTL, sbSize, sbStorage, sbRepoRef string
	sbRepo, sbAllowProdData, sbWait, sbStdin, sbDeleteYes          bool
	sbSetEnv                                                       []string
	sbExecTimeout                                                  time.Duration
	sbLogsContainer                                                string
	sbLogsTail                                                     int
)

// sandboxCpMax keeps an upload, base64-encoded, under the server's 16 MiB
// exec body.
const sandboxCpMax = 11 << 20

var sandboxCmd = &cobra.Command{
	Use:   "sandbox",
	Short: "Disposable pods to exec into: a service's image, an environment's databases, a TTL",
	Long: `A sandbox is a pod that sleeps until it expires, for you or an agent to run
commands in. It runs as one environment: its network rules and the
databases that environment owns. Production's addons and the service's
and project's shared secrets are never mounted unless a project admin
passes --allow-production-data. Without the admin role you get only the
environment's own databases.

Editors may create sandboxes outside production; production needs a
project admin. Sandboxes are deleted at their TTL (default 2h, at most 24h
after creation; kuso sandbox extend moves it), and a project holds at most
KUSO_SANDBOX_MAX_PER_PROJECT live ones (default 5).`,
}

var sandboxCreateCmd = &cobra.Command{
	Use:   "create <project>",
	Short: "Create a sandbox",
	Example: `  kuso sandbox create shop --service web --env staging --repo --wait
  kuso sandbox create shop --service web --env staging --repo-ref feat/x --ttl 4h
  kuso sandbox create shop --env staging --image node:22 --size large --storage 20Gi`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		vars, err := parseRunEnvFlags(sbSetEnv)
		if err != nil {
			return err
		}
		req := kusoApi.CreateSandboxRequest{
			Service: sbService, Env: sbEnv, Image: sbImage, TTL: sbTTL, Size: sbSize, Storage: sbStorage,
			Vars: vars, AllowProductionData: sbAllowProdData,
		}
		if sbRepo || sbRepoRef != "" {
			req.Repo = &kusoApi.SandboxRepoRequest{Ref: sbRepoRef}
		}
		resp, err := api.CreateSandbox(args[0], req)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("create sandbox: %w", err)
		}
		var sb kusoApi.Sandbox
		if err := json.Unmarshal(resp.Body(), &sb); err != nil {
			return fmt.Errorf("decode sandbox: %w", err)
		}
		fmt.Fprintf(os.Stderr, "sandbox %s created in %s (image %s), expires %s\n", sb.Name, sb.Env, sb.Image, sb.ExpiresAt.Local().Format(time.RFC3339))
		if len(sb.Withheld) > 0 {
			fmt.Fprintf(os.Stderr, "  withheld (production's or not yours to read): %s\n", strings.Join(sb.Withheld, ", "))
		}
		if sb.Repo != nil {
			fmt.Fprintf(os.Stderr, "  checking out %s at %s into /workspace/src\n", sb.Repo.URL, sb.Repo.Ref)
		}
		jsonResult = &sb
		if sbWait {
			if err := waitSandbox(args[0], &sb); err != nil {
				return err
			}
		}
		fmt.Fprintf(os.Stderr, "  run commands with: kuso sandbox exec %s %s -- <command>\n", args[0], sb.Name)
		return nil
	},
}

// waitSandbox blocks until the sandbox runs, or fails to.
func waitSandbox(project string, sb *kusoApi.Sandbox) error {
	deadline := time.Now().Add(10 * time.Minute)
	last := ""
	for {
		resp, err := api.GetSandbox(project, sb.Name)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get sandbox: %w", err)
		}
		if err := json.Unmarshal(resp.Body(), sb); err != nil {
			return fmt.Errorf("decode sandbox: %w", err)
		}
		switch sb.Phase {
		case "running":
			fmt.Fprintf(os.Stderr, "sandbox %s is running\n", sb.Name)
			return nil
		case "failed", "succeeded", "cancelled":
			return fmt.Errorf("sandbox %s ended (%s): %s; see kuso sandbox logs %s %s --container clone", sb.Name, sb.Phase, sb.Message, project, sb.Name)
		}
		if sb.Message != "" && sb.Message != last {
			last = sb.Message
			fmt.Fprintf(os.Stderr, "waiting: %s\n", sb.Message)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("sandbox %s still %s after 10m", sb.Name, sb.Phase)
		}
		time.Sleep(2 * time.Second)
	}
}

var sandboxListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List a project's sandboxes, newest first",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListSandboxes(args[0], sbEnv)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("list sandboxes: %w", err)
		}
		var list []kusoApi.Sandbox
		if err := json.Unmarshal(resp.Body(), &list); err != nil {
			return fmt.Errorf("decode sandboxes: %w", err)
		}
		if outputFormat == "json" {
			return jsonOut(list)
		}
		if len(list) == 0 {
			fmt.Println("No sandboxes.")
			return nil
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"NAME", "ENV", "SERVICE", "PHASE", "EXPIRES IN", "CREATED BY"})
		for _, s := range list {
			t.Append([]string{s.Name, s.Env, s.Service, s.Phase, time.Until(s.ExpiresAt).Round(time.Minute).String(), s.CreatedBy})
		}
		t.Render()
		return nil
	},
}

var sandboxExecCmd = &cobra.Command{
	Use:   "exec <project> <sandbox> -- <command…>",
	Short: "Run one command in a sandbox and print its output",
	Long: `Runs the command in the sandbox's container (no shell: pass sh -c "..." for
one) and exits with its exit code. Output is returned when the command ends,
up to 4 MiB per stream. Start long jobs in the background (nohup ... &).`,
	Example: `  kuso sandbox exec shop shop-web-sbx-abc -- npm test
  kuso sandbox exec shop shop-web-sbx-abc -- sh -c 'psql "$DATABASE_URL" -c "select 1"'
  echo hi | kuso sandbox exec shop shop-web-sbx-abc --stdin -- cat`,
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.SandboxExecRequest{Command: args[2:], TimeoutSeconds: int(sbExecTimeout / time.Second)}
		if sbStdin {
			in, err := io.ReadAll(io.LimitReader(os.Stdin, sandboxCpMax+1))
			if err != nil {
				return fmt.Errorf("read stdin: %w", err)
			}
			if len(in) > sandboxCpMax {
				return fmt.Errorf("stdin is over %d MiB", sandboxCpMax>>20)
			}
			req.Stdin, req.Base64 = base64.StdEncoding.EncodeToString(in), true
		}
		res, err := execSandbox(args[0], args[1], req)
		if err != nil {
			return err
		}
		if err := writeExecOutput(res); err != nil {
			return err
		}
		jsonResult = res
		return execExit(res)
	},
}

func execSandbox(project, name string, req kusoApi.SandboxExecRequest) (*kusoApi.SandboxExecResult, error) {
	resp, err := api.ExecSandbox(project, name, req)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}
	var res kusoApi.SandboxExecResult
	if err := json.Unmarshal(resp.Body(), &res); err != nil {
		return nil, fmt.Errorf("decode exec result: %w", err)
	}
	return &res, nil
}

func writeExecOutput(res *kusoApi.SandboxExecResult) error {
	for _, s := range []struct {
		text string
		to   *os.File
	}{{res.Stdout, os.Stdout}, {res.Stderr, os.Stderr}} {
		b := []byte(s.text)
		if res.Base64 {
			var err error
			if b, err = base64.StdEncoding.DecodeString(s.text); err != nil {
				return fmt.Errorf("decode output: %w", err)
			}
		}
		_, _ = s.to.Write(b)
	}
	return nil
}

func execExit(res *kusoApi.SandboxExecResult) error {
	switch {
	case res.Error != "":
		return &exitError{msg: res.Error, code: 1}
	case res.ExitCode != nil && *res.ExitCode != 0:
		return &exitError{msg: fmt.Sprintf("command exited %d", *res.ExitCode), code: *res.ExitCode}
	}
	return nil
}

var sandboxCpCmd = &cobra.Command{
	Use:   "cp <project> <sandbox> <source> <destination>",
	Short: "Copy one file to or from a sandbox",
	Long: `Copies one file between this machine and a sandbox. The side in the sandbox
starts with a colon; a relative path there is relative to the working
directory (/workspace/src with a checkout, else /workspace). Uploads take up
to 11 MiB, downloads up to 4 MiB. Uploading needs sh and cat in the image,
downloading cat. For a directory, tar it first.`,
	Example: `  kuso sandbox cp shop shop-web-sbx-abc ./fixture.sql :fixture.sql
  kuso sandbox cp shop shop-web-sbx-abc :/workspace/src/coverage/report.txt ./report.txt`,
	Args: cobra.ExactArgs(4),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		project, name, src, dst := args[0], args[1], args[2], args[3]
		remoteSrc, remoteDst := strings.HasPrefix(src, ":"), strings.HasPrefix(dst, ":")
		if remoteSrc == remoteDst {
			return errors.New("exactly one of source and destination must be in the sandbox (start it with a colon, like :/workspace/file)")
		}
		if remoteSrc {
			return sandboxDownload(project, name, src[1:], dst)
		}
		return sandboxUpload(project, name, src, dst[1:])
	},
}

func sandboxRemotePath(p string) (string, error) {
	if p == "" || strings.ContainsAny(p, "\x00\n\r") {
		return "", fmt.Errorf("bad path in the sandbox: %q", p)
	}
	return p, nil
}

func sandboxUpload(project, name, local, remote string) error {
	remote, err := sandboxRemotePath(remote)
	if err != nil {
		return err
	}
	fi, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; tar a directory first", local)
	}
	if fi.Size() > sandboxCpMax {
		return fmt.Errorf("%s is over %d MiB", local, sandboxCpMax>>20)
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	res, err := execSandbox(project, name, kusoApi.SandboxExecRequest{
		Command: []string{"sh", "-c", `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`, "sh", remote},
		Stdin:   base64.StdEncoding.EncodeToString(data), Base64: true,
	})
	if err != nil {
		return err
	}
	if err := execExit(res); err != nil {
		_ = writeExecOutput(res)
		return err
	}
	fmt.Fprintf(os.Stderr, "copied %d bytes to %s\n", len(data), remote)
	return nil
}

func sandboxDownload(project, name, remote, local string) error {
	remote, err := sandboxRemotePath(remote)
	if err != nil {
		return err
	}
	res, err := execSandbox(project, name, kusoApi.SandboxExecRequest{Command: []string{"cat", "--", remote}, Base64: true})
	if err != nil {
		return err
	}
	if res.Truncated {
		return errors.New("the file is over 4 MiB; compress or split it in the sandbox first")
	}
	if err := execExit(res); err != nil {
		_ = writeExecOutput(&kusoApi.SandboxExecResult{Stderr: res.Stderr, Base64: true})
		return err
	}
	data, err := base64.StdEncoding.DecodeString(res.Stdout)
	if err != nil {
		return fmt.Errorf("decode file: %w", err)
	}
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		local = filepath.Join(local, filepath.Base(remote))
	}
	if err := os.WriteFile(local, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "copied %d bytes to %s\n", len(data), local)
	return nil
}

var sandboxLogsCmd = &cobra.Command{
	Use:   "logs <project> <sandbox>",
	Short: "Print a sandbox container's log (clone shows the checkout)",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.SandboxLogs(args[0], args[1], sbLogsContainer, sbLogsTail)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("sandbox logs: %w", err)
		}
		var out struct {
			Log string `json:"log"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode logs: %w", err)
		}
		fmt.Print(out.Log)
		return nil
	},
}

var sandboxExtendCmd = &cobra.Command{
	Use:     "extend <project> <sandbox>",
	Short:   "Move a sandbox's expiry to --ttl from now (at most 24h after it was created)",
	Example: `  kuso sandbox extend shop shop-web-sbx-abc --ttl 4h`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ExtendSandbox(args[0], args[1], sbTTL)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("extend sandbox: %w", err)
		}
		var sb kusoApi.Sandbox
		if err := json.Unmarshal(resp.Body(), &sb); err != nil {
			return fmt.Errorf("decode sandbox: %w", err)
		}
		fmt.Printf("sandbox %s now expires %s\n", sb.Name, sb.ExpiresAt.Local().Format(time.RFC3339))
		return nil
	},
}

var sandboxDeleteCmd = &cobra.Command{
	Use:     "delete <project> <sandbox>",
	Aliases: []string{"rm"},
	Short:   "Delete a sandbox and its workspace",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(sbDeleteYes, fmt.Sprintf("Delete sandbox %s/%s and everything in its workspace?", args[0], args[1])); err != nil {
			return err
		}
		resp, err := api.DeleteSandbox(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("delete sandbox: %w", err)
		}
		fmt.Printf("sandbox %s/%s deleted\n", args[0], args[1])
		return nil
	},
}

func init() {
	f := sandboxCreateCmd.Flags()
	f.StringVar(&sbService, "service", "", "service whose image and environment it uses (else pass --image)")
	f.StringVar(&sbEnv, "env", "", "`environment` it runs as (staging, preview-pr-N); default production, which needs a project admin")
	f.StringVar(&sbImage, "image", "", "image to run instead of the service's (repository[:tag])")
	f.StringVar(&sbTTL, "ttl", "", "lifetime, such as 30m, 4h or 1d (default 2h, at most 24h)")
	f.StringVar(&sbSize, "size", "", "pod-size preset (kuso instance-config podsize list); default the instance default")
	f.StringVar(&sbStorage, "storage", "", "workspace size, such as 10Gi (default 5Gi, at most 50Gi)")
	f.BoolVar(&sbRepo, "repo", false, "check the service's repository out into /workspace/src at the branch the environment deploys")
	f.StringVar(&sbRepoRef, "repo-ref", "", "check the repository out at this branch, tag or commit (implies --repo)")
	f.StringArrayVarP(&sbSetEnv, "set-env", "e", nil, "extra variable as `KEY=VALUE`, repeatable")
	f.BoolVar(&sbAllowProdData, "allow-production-data", false, "also mount production's addons and shared secrets (project admins only)")
	f.BoolVar(&sbWait, "wait", false, "block until the sandbox runs")
	sandboxListCmd.Flags().StringVar(&sbEnv, "env", "", "only sandboxes of this `environment` (required for access limited to environments)")
	sandboxListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	sandboxExecCmd.Flags().DurationVar(&sbExecTimeout, "timeout", 0, "stop the command after this long (default 5m, at most 30m)")
	sandboxExecCmd.Flags().BoolVar(&sbStdin, "stdin", false, "send this process's stdin to the command (up to 11 MiB)")
	sandboxLogsCmd.Flags().StringVar(&sbLogsContainer, "container", "run", "run, clone or wait-for-addons")
	sandboxLogsCmd.Flags().IntVar(&sbLogsTail, "tail", 500, "lines from the end")
	sandboxExtendCmd.Flags().StringVar(&sbTTL, "ttl", "", "new lifetime from now, such as 2h (default 2h)")
	sandboxDeleteCmd.Flags().BoolVarP(&sbDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	sandboxCmd.AddCommand(sandboxCreateCmd, sandboxListCmd, sandboxExecCmd, sandboxCpCmd, sandboxLogsCmd, sandboxExtendCmd, sandboxDeleteCmd)
	rootCmd.AddCommand(sandboxCmd)
}
