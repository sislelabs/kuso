package version

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"net/http"
	"strings"
	"time"
)

var (
	versionCmd = &cobra.Command{
		Use:   "version",
		Short: "Print the version number of kusoCli",
		Long:  "Print the version number of kusoCli",
		RunE: func(cmd *cobra.Command, args []string) error {
			switch output {
			case "json":
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(currentInfo())
			case "text":
				fmt.Println(GetVersionInfo())
				fmt.Println("Server: " + serverVersionLine())
				if Identity != nil {
					fmt.Println("Identity: " + Identity())
				}
				return nil
			default:
				return fmt.Errorf("unsupported output format %q (want text or json)", output)
			}
		},
	}
	subLatestCmd = &cobra.Command{
		Use:   "latest",
		Short: "Print the latest version number of kusoCli",
		Long:  "Print the latest version number of kusoCli",
		RunE: func(cmd *cobra.Command, args []string) error {
			latest, err := latestVersionFromGit()
			if err != nil {
				return err
			}
			fmt.Println("Latest version: " + latest)
			return nil
		},
	}
	subCmdCheck = &cobra.Command{
		Use:   "check",
		Short: "Check if the current version is the latest version of kusoCli",
		Long:  "Check if the current version is the latest version of kusoCli",
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := versionCheck()
			if err != nil {
				return err
			}
			fmt.Println(out)
			return nil
		},
	}
	//subCmdUpgrade = &cobra.Command{
	//	Use:   "upgrade",
	//	Short: "Upgrade kusoCli to the latest version",
	//	Long:  "Upgrade kusoCli to the latest version",
	//	Run: func(cmd *cobra.Command, args []string) {
	//		syncCmd := CmdUpgradeCLIAndCheck()
	//		if err := syncCmd.Start(); err != nil {
	//			fmt.Println("Error: " + err.Error())
	//		}
	//	},
	//}
	//subCmdUpgradeCheck = &cobra.Command{
	//	Use:    "check",
	//	Hidden: true,
	//	RunE: func(cmd *cobra.Command, args []string) error {
	//		return UpgradeCLI()
	//	},
	//}
)

const gitModelUrl = "https://github.com/sislelabs/kuso"

//go:embed CLI_VERSION
var embeddedVersion string

// ldflagsVersion is set at build time via:
//
//	go build -ldflags="-X kuso/cli/cmd/kusoCli/version.ldflagsVersion=$(git describe --tags --always)"
//
// Falls back to the embedded CLI_VERSION file (kept in sync by
// hack/release.sh) so dev builds without ldflags still report something.
var ldflagsVersion string

func GetVersion() string {
	if v := strings.TrimSpace(ldflagsVersion); v != "" {
		return v
	}
	if v := strings.TrimSpace(embeddedVersion); v != "" {
		return v
	}
	return "dev"
}

func GetGitModelUrl() string {
	return gitModelUrl
}

func GetVersionInfo() string {
	return "Version: " + GetVersion() + "\n" + "Git repository: " + GetGitModelUrl()
}

// latestReleaseURL is a var so tests can point it at a local server.
var latestReleaseURL = gitModelUrl + "/releases/latest"

func latestVersionFromGit() (string, error) {
	netClient := &http.Client{
		Timeout: time.Second * 10,
	}
	response, err := netClient.Get(latestReleaseURL)
	if err != nil {
		return "", fmt.Errorf("fetch latest release: %w", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch latest release: %s", response.Status)
	}
	tag := strings.Split(response.Request.URL.Path, "/")
	return tag[len(tag)-1], nil
}

func versionCheck() (string, error) {
	latest, err := latestVersionFromGit()
	if err != nil {
		return "", err
	}
	out := GetVersionInfo() + "\nLatest version: " + latest + "\n"
	if GetVersion() == latest {
		return out + "You are using the latest version.", nil
	}
	return out + "You are using an outdated version.\n" + "Update the CLI with: curl -fsSL https://<your-instance>/install-cli.sh | sh\n(`kuso upgrade` upgrades the server, not the CLI.)", nil
}

//func UpgradeCLI() error {
//	if GetVersion() == GetLatestVersionFromGit() {
//		fmt.Println("You are using the latest version.")
//		return nil
//	} else {
//		netClient := &http.Client{
//			Timeout: time.Second * 10,
//		}
//
//		response, err := netClient.Get(gitModelUrl + "/releases/latest")
//		if err != nil {
//			return err
//		}
//
//		latestVersion := response.Status
//
//		if latestVersion == "200 OK" {
//			return fmt.Errorf("error: %s", latestVersion)
//		}
//
//		fileUrl := gitModelUrl + "/releases/download/" + latestVersion + "/kusoCli"
//
//		// Download the file
//		response, err = netClient.Get(fileUrl)
//		if err != nil {
//			return fmt.Errorf("error: %s", err)
//		}
//
//		// Save the file
//		writeFile, err := os.Create("kusoCli")
//		if err != nil {
//			return fmt.Errorf("error: %s", err)
//		}
//		defer func(writeFile *os.File) {
//			_ = writeFile.Close()
//		}(writeFile)
//
//		fileInfo, err := writeFile.Stat()
//		if err != nil {
//			return fmt.Errorf("error: %s", err)
//		}
//
//		fileMode := fileInfo.Mode()
//		if err := writeFile.Chmod(fileMode); err != nil {
//			return fmt.Errorf("error: %s", err)
//		}
//
//		currentExecutable, err := os.Executable()
//		if err != nil {
//			return fmt.Errorf("error: %s", err)
//		}
//
//		cmdCopy := "cp " + currentExecutable + " " + currentExecutable + ".old"
//		cmdRemove := "rm " + currentExecutable
//		cmdRename := "mv kusoCli " + currentExecutable
//		cmdUpgradeSpawner := cmdCopy + " && " + cmdRemove + " && " + cmdRename
//
//		spawner := os.Getenv("SHELL")
//		if spawner == "" {
//			spawner = "/bin/sh"
//		}
//
//		cmd := exec.Command(spawner, "-c", cmdUpgradeSpawner)
//		return cmd.Run()
//	}
//}
//
//func CmdUpgradeCLIAndCheck() *exec.Cmd {
//	cmd := exec.Command("kuso", "upgrade", "check")
//	return cmd
//}

var output string

type versionInfo struct {
	Version     string `json:"version"`
	Repository  string `json:"repository"`
	Server      string `json:"server,omitempty"`
	ServerError string `json:"serverError,omitempty"`
	Identity    string `json:"identity,omitempty"`
}

func currentInfo() versionInfo {
	out := versionInfo{Version: GetVersion(), Repository: GetGitModelUrl()}
	if ServerVersion == nil {
		out.ServerError = "no instance configured"
	} else if v, err := ServerVersion(); err != nil {
		out.ServerError = err.Error()
	} else {
		out.Server = v
	}
	if Identity != nil {
		out.Identity = Identity()
	}
	return out
}

func init() {
	versionCmd.Flags().StringVarP(&output, "output", "o", "text", "output format [text, json]")
}

func CliCommand() *cobra.Command {
	versionCmd.AddCommand(subLatestCmd)
	versionCmd.AddCommand(subCmdCheck)
	//subCmdUpgrade.AddCommand(subCmdUpgradeCheck)
	//versionCmd.AddCommand(subCmdUpgrade)
	return versionCmd
}

// ServerVersion is set by the root command to ask the logged-in instance
// for its version. Left nil when the CLI runs without an instance.
var ServerVersion func() (string, error)

// Identity says whose credentials the CLI sends and why; set by the root
// command.
var Identity func() string

// serverVersionLine keeps `kuso version` honest: it used to print only the
// CLI's own build, and readers took that for the cluster's version. Both
// now appear, and a missing login says so instead of implying anything.
func serverVersionLine() string {
	if ServerVersion == nil {
		return "unknown (no instance configured)"
	}
	v, err := ServerVersion()
	if err != nil {
		return "unknown (" + err.Error() + ")"
	}
	return v
}
