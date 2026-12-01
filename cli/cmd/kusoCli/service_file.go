package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// service_file.go: `kuso service file list|show|set|rm`, single files kuso
// mounts into a service's containers.

var (
	serviceFileOutput   string
	serviceFileFromFile string
	serviceFileSecret   string
	serviceFileMode     string
	serviceFileRmYes    bool
)

func fetchFiles(project, service string) ([]kusoApi.ServiceFile, error) {
	resp, err := api.ListFiles(project, service)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	var out struct {
		Files []kusoApi.ServiceFile `json:"files"`
	}
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if out.Files == nil {
		out.Files = []kusoApi.ServiceFile{}
	}
	return out.Files, nil
}

// fileSource says where a file comes from.
func fileSource(f kusoApi.ServiceFile) string {
	if f.SecretKey != "" {
		return "secret " + f.SecretKey
	}
	return "content"
}

func newServiceFileCmd() *cobra.Command {
	group := &cobra.Command{
		Use:     "file",
		Aliases: []string{"files"},
		Short:   "Mount config and secret files into a service",
	}

	list := &cobra.Command{
		Use:     "list <project> <service>",
		Aliases: []string{"ls"},
		Short:   "List a service's mounted files",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			files, err := fetchFiles(args[0], args[1])
			if err != nil {
				return err
			}
			if serviceFileOutput == "json" {
				return jsonOut(files)
			}
			if len(files) == 0 {
				fmt.Printf("service %s/%s has no files\n", args[0], args[1])
				return nil
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"PATH", "FROM", "MODE", "NOT MOUNTED IN"})
			for _, f := range files {
				mode := f.Mode
				if mode == "" {
					mode = "0444"
				}
				t.Append([]string{f.Path, fileSource(f), mode, orDash(strings.Join(f.Missing, ", "))})
			}
			t.Render()
			return nil
		},
	}
	list.Flags().StringVarP(&serviceFileOutput, "output", "o", "table", "output format [table, json]")

	show := &cobra.Command{
		Use:   "show <project> <service> <path>",
		Short: "Print a file's content (secret files are never printed)",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			files, err := fetchFiles(args[0], args[1])
			if err != nil {
				return err
			}
			for _, f := range files {
				if f.Path != args[2] {
					continue
				}
				if f.SecretKey != "" {
					return fmt.Errorf("%s comes from secret %s, which kuso does not print", f.Path, f.SecretKey)
				}
				fmt.Print(f.Content)
				return nil
			}
			return fmt.Errorf("%s/%s has no file %s", args[0], args[1], args[2])
		},
	}

	set := &cobra.Command{
		Use:   "set <project> <service> <path> [-]",
		Short: "Mount a file, or replace the one at that path (redeploys the service)",
		Long: `Mount one file at <path> in every container of the service. Its text comes
from --from-file or stdin (-); --secret mounts a secret set with
'kuso secret set' instead, so the value is never in the service's config. An
environment with its own value for that secret mounts its own.

Use --secret for credentials: plain content is readable to project admins and
in kuso.yml. A secret that isn't set yet is fine; the file appears once it is.

The file is read-only and the directory around it stays as the image has it.
Content can be 64 KiB (256 KiB together, 32 files), a secret 100 KiB. System
paths (/bin, /lib, /proc, /etc/passwd, ...) and paths on a volume are refused.
Files are mounted in the service and its release hook, not in crons and runs.

Needs the project admin role: a mounted file can be code.`,
		Example: `  kuso service file set shop web /etc/nginx/nginx.conf --from-file ./nginx.conf
  kuso secret set shop web GCP_SA --from-file ./sa.json
  kuso service file set shop web /etc/gcp/sa.json --secret GCP_SA --mode 0440
  cat prometheus.yml | kuso service file set shop prom /etc/prometheus/prometheus.yml -`,
		Args: cobra.RangeArgs(3, 4),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			f := kusoApi.ServiceFile{Path: args[2], SecretKey: serviceFileSecret, Mode: serviceFileMode}
			if serviceFileSecret != "" {
				if serviceFileFromFile != "" || len(args) == 4 {
					return fmt.Errorf("--secret mounts a secret that is already set; it can't be combined with content")
				}
			} else {
				content, err := fileContent(args[3:], serviceFileFromFile)
				if err != nil {
					return err
				}
				f.Content = content
			}
			resp, err := api.SetFile(args[0], args[1], f)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("set file: %w", err)
			}
			fmt.Printf("%s is mounted in %s/%s from %s\n", f.Path, args[0], args[1], fileSource(f))
			return nil
		},
	}
	set.Flags().StringVar(&serviceFileFromFile, "from-file", "", "read the content from this local file")
	set.Flags().StringVar(&serviceFileSecret, "secret", "", "mount this secret of the service (set it with 'kuso secret set')")
	set.Flags().StringVar(&serviceFileMode, "mode", "", "octal permission (default 0444)")
	addRolloutWait(set, "")

	rm := &cobra.Command{
		Use:     "rm <project> <service> <path>",
		Aliases: []string{"remove", "delete"},
		Short:   "Unmount a file from a service (redeploys it)",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if api == nil {
				return fmt.Errorf("not logged in; run 'kuso login' first")
			}
			if err := confirmDestructive(serviceFileRmYes, fmt.Sprintf(
				"Remove %s from %s/%s? Its content is deleted from kuso and the pods restart without it.", args[2], args[0], args[1])); err != nil {
				return err
			}
			resp, err := api.DeleteFile(args[0], args[1], args[2])
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("remove file: %w", err)
			}
			fmt.Printf("%s removed from %s/%s\n", args[2], args[0], args[1])
			return nil
		},
	}
	rm.Flags().BoolVarP(&serviceFileRmYes, "yes", "y", false, "skip the confirmation prompt")
	addRolloutWait(rm, "")

	group.AddCommand(list, show, set, rm)
	return group
}

// fileContent reads a file's text as it is: unlike a secret value, its last
// newline is kept.
func fileContent(rest []string, fromFile string) (string, error) {
	switch {
	case fromFile != "" && len(rest) > 0:
		return "", fmt.Errorf("pass the content with --from-file or on stdin (-), not both")
	case fromFile != "":
		b, err := os.ReadFile(fromFile)
		if err != nil {
			return "", fmt.Errorf("read --from-file: %w", err)
		}
		return string(b), nil
	case len(rest) == 1 && rest[0] == "-":
		b, err := io.ReadAll(secretStdin)
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		return string(b), nil
	case len(rest) == 1:
		return "", fmt.Errorf("unexpected %q: pass the content with --from-file or on stdin (-)", rest[0])
	}
	return "", fmt.Errorf("missing content: pass --from-file, - to read stdin, or --secret")
}

func init() {
	projectServiceCmd.AddCommand(newServiceFileCmd())
	serviceCmd.AddCommand(newServiceFileCmd())
}
