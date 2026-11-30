package kusoCli

// `kuso remote` family — manage multiple kuso server entries in
// ~/.kuso/kuso.yaml. A "remote" here = an Instance.
//
//   kuso remote                 list configured instances
//   kuso remote create          interactive wizard for a new instance
//   kuso remote select <name>   switch which instance commands target
//   kuso remote delete <name>   remove an instance from local config

import (
	"fmt"
	"os"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"
)

var remoteCmd = &cobra.Command{
	Use:     "remote",
	Args:    cobra.NoArgs,
	Aliases: []string{"r", "remotes"},
	Short:   "Manage configured kuso instances",
	RunE: func(cmd *cobra.Command, args []string) error {
		if remoteOutput == "json" {
			return jsonOut(remoteRows())
		}
		printRemotes()
		return nil
	},
}

var remoteOutput string

type remoteRow struct {
	Name          string `json:"name"`
	APIURL        string `json:"apiUrl"`
	Active        bool   `json:"active"`
	Authenticated bool   `json:"authenticated"`
	Config        string `json:"config"`
}

func remoteRows() []remoteRow {
	rows := make([]remoteRow, 0, len(instanceNameList))
	for _, name := range instanceNameList {
		rows = append(rows, remoteRow{
			Name: name, APIURL: instanceList[name].ApiUrl, Active: name == currentInstanceName,
			Authenticated: credentialsConfig.GetString(name) != "", Config: instanceList[name].ConfigPath,
		})
	}
	return rows
}

var remoteCreateCmd = &cobra.Command{
	Use:     "create",
	Args:    cobra.NoArgs,
	Aliases: []string{"new", "add"},
	Short:   "Add a new kuso instance to the local config",
	RunE: func(cmd *cobra.Command, args []string) error {
		return createRemote()
	},
}

var remoteSelectCmd = &cobra.Command{
	Use:     "select [name]",
	Aliases: []string{"use"},
	Args:    cobra.MaximumNArgs(1),
	Short:   "Switch the active kuso instance",
	RunE: func(cmd *cobra.Command, args []string) error {
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		if name == "" {
			name = selectFromList("Pick an instance", instanceNameList, currentInstanceName)
		}
		if name == "" {
			return fmt.Errorf("no instance selected")
		}
		return selectRemote(name)
	},
}

var remoteDeleteYes bool

var remoteDeleteCmd = &cobra.Command{
	Use:     "delete [name]",
	Aliases: []string{"rm", "del"},
	Args:    cobra.MaximumNArgs(1),
	Short:   "Remove an instance from the local config",
	Long: `Remove a saved instance entry and its stored token from the local
~/.kuso config. If it is the active instance, no instance is selected
afterwards — commands fail
until you 'kuso remote select' another or re-add this one with
'kuso remote add' + 'kuso login'.

Prompts for confirmation unless --yes.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		if name == "" {
			name = selectFromList("Pick an instance to delete", instanceNameList, "")
		}
		if name == "" {
			return fmt.Errorf("no instance selected")
		}
		if err := confirmDestructive(remoteDeleteYes,
			fmt.Sprintf("Remove instance %q from the local config?", name)); err != nil {
			return err
		}
		return deleteRemote(name)
	},
}

func init() {
	rootCmd.AddCommand(remoteCmd)
	remoteCmd.Flags().StringVarP(&remoteOutput, "output", "o", "table", "output format [table, json]")
	remoteCmd.AddCommand(remoteCreateCmd, remoteSelectCmd, remoteDeleteCmd)
	remoteDeleteCmd.Flags().BoolVarP(&remoteDeleteYes, "yes", "y", false, "skip the confirmation prompt")
}

// printRemotes renders the instance table. Active + auth columns use
// a checkmark glyph (more compact than text in a column header).
func printRemotes() {
	t := tablewriter.NewWriter(os.Stdout)
	t.SetHeader([]string{"Active", "Auth", "Name", "API URL", "Config"})
	t.SetAutoWrapText(false)
	t.SetAutoFormatHeaders(true)
	t.SetBorder(false)
	t.SetCenterSeparator("")
	t.SetRowSeparator("")
	t.SetTablePadding("\t")
	t.SetNoWhiteSpace(true)
	tick := func(b bool) string {
		if b {
			return "✔"
		}
		return ""
	}
	for _, r := range remoteRows() {
		t.Append([]string{tick(r.Active), tick(r.Authenticated), r.Name, r.APIURL, r.Config})
	}
	t.Render()
}

// createRemote runs the interactive wizard for a fresh instance.
// Asked: name + API URL. The instance is added and made current; the
// user is then expected to run `kuso login` to mint a token.
func createRemote() error {
	name := promptLine("Instance name", "(unique, e.g. prod, staging)", "")
	if name == "" {
		return fmt.Errorf("instance name is required")
	}
	apiURL := promptLine("API URL", "(e.g. https://kuso.example.com)", "")
	if apiURL == "" {
		return fmt.Errorf("API URL is required")
	}

	if instanceList == nil {
		instanceList = map[string]Instance{}
	}
	cfgPath := defaultConfigPath()
	instanceList[name] = Instance{
		Name:       name,
		ApiUrl:     apiURL,
		IacBaseDir: ".kuso",
		ConfigPath: cfgPath,
	}
	if !contains(instanceNameList, name) {
		instanceNameList = append(instanceNameList, name)
	}
	currentInstanceName = name
	currentInstance = instanceList[name]
	if err := saveInstances(); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	api.SetApiUrl(apiURL, "")
	fmt.Println("Added instance:", name, "→", apiURL)
	fmt.Println("Run `kuso login` to authenticate.")
	return nil
}

// selectRemote switches the active instance and re-points the API
// client at it. We swap the bearer token at the same time so the next
// request is authenticated against the chosen instance.
func selectRemote(name string) error {
	inst, ok := instanceList[name]
	if !ok {
		return fmt.Errorf("instance %q not found", name)
	}
	currentInstanceName = name
	currentInstance = inst
	if err := saveInstances(); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	api.SetApiUrl(inst.ApiUrl, credentialsConfig.GetString(name))
	fmt.Println("Switched to:", name)
	return nil
}

// deleteRemote removes an instance from kuso.yaml and its token from
// credentials.yaml — a token left behind is still picked up by the
// hostname fallback in resolveToken whenever KUSO_URL points there.
func deleteRemote(name string) error {
	if _, ok := instanceList[name]; !ok {
		return fmt.Errorf("instance %q not found", name)
	}
	delete(instanceList, name)
	out := instanceNameList[:0]
	for _, n := range instanceNameList {
		if n != name {
			out = append(out, n)
		}
	}
	instanceNameList = out
	if currentInstanceName == name {
		currentInstanceName = ""
		currentInstance = Instance{}
	}
	if err := saveInstances(); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	if _, err := deleteToken(name); err != nil {
		return fmt.Errorf("instance removed, but its token is still in ~/.kuso/credentials.yaml: %w", err)
	}
	fmt.Println("Deleted instance:", name)
	return nil
}
