package kusoCli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Many commands inherit a persistent -o from their group, so they
// accepted -o json and printed text anyway, while JSON-only views
// accepted -o table and printed JSON. Commands are tagged here;
// enforceOutputContracts rejects a format they can't honour and gives the
// rest a generic -o json (output_json.go).
const (
	outputAnnotation = "kuso.output"
	outputJSONOnly   = "json"
)

func markOutput(kind string, cmds ...*cobra.Command) {
	for _, c := range cmds {
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[outputAnnotation] = kind
	}
}

func init() {
	// These inherit their group's -o but have no renderer of their own.
	markOutput(outputGeneric,
		envSetCmd, envUnsetCmd, envShareCmd, envUnshareCmd,
		secretSetCmd, secretUnsetCmd,
		roleCreateCmd, roleEditCmd, roleDeleteCmd,
		githubRefreshCmd, githubConfigureCmd, githubOauthAppPrepareCmd, githubOauthAppSetCmd,
		instanceConfigSetCmd, buildSettingsSetCmd, sessionSettingsSetCmd, networkSettingsSetCmd, authSettingsSetCmd,
		instanceConfigPodSizeCreateCmd, instanceConfigPodSizeEditCmd, instanceConfigPodSizeDeleteCmd, instanceConfigPodSizeDefaultCmd,
		trashPurgeCmd,
	)
	markOutput(outputJSONOnly,
		instanceConfigGetCmd, buildSettingsGetCmd, sessionSettingsGetCmd,
		githubCheckRepoCmd, githubDetectRuntimeCmd, githubScanAddonsCmd,
		inviteLookupCmd, userProfileCmd, revisionShowCmd,
	)
}

// checkOutputContract errors when -o was passed explicitly with a value
// the command can't produce.
func checkOutputContract(cmd *cobra.Command) error {
	kind := cmd.Annotations[outputAnnotation]
	if kind == "" {
		return nil
	}
	f := cmd.Flags().Lookup("output")
	if f == nil || !f.Changed {
		return nil
	}
	v := f.Value.String()
	if kind == outputJSONOnly && v != "json" {
		return fmt.Errorf("%s only prints JSON; -o %s is not supported", cmd.CommandPath(), v)
	}
	return nil
}

func enforceOutputContracts(root *cobra.Command) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Annotations[outputAnnotation] != "" && c.PreRunE == nil {
			c.PreRunE = func(cmd *cobra.Command, _ []string) error { return checkOutputContract(cmd) }
		}
		addGenericOutput(c)
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
}

var (
	outputFormatUsage = regexp.MustCompile(`^output format\b([^;]*)`)
	outputFormatWord  = regexp.MustCompile(`[a-z]+`)
)

// outputFormats lists the formats an -o flag names in its help text, nil
// when the flag is not a format flag (env pull's file, the retired file
// aliases). Text and table both mean the form for people.
func outputFormats(f *pflag.Flag) []string {
	m := outputFormatUsage.FindStringSubmatch(f.Usage)
	if m == nil {
		return nil
	}
	formats := outputFormatWord.FindAllString(m[1], -1)
	if slices.Contains(formats, "table") || slices.Contains(formats, "text") {
		for _, alias := range []string{"table", "text"} {
			if !slices.Contains(formats, alias) {
				formats = append(formats, alias)
			}
		}
	}
	return formats
}

// checkOutputFormat refuses an -o value the command's help does not name.
// Most commands only compare it with "json", so `-o yaml` or `-o JSON`
// printed the text form and exited 0.
func checkOutputFormat(cmd *cobra.Command) error {
	f := cmd.Flags().Lookup("output")
	if f == nil || !f.Changed {
		return nil
	}
	if cmd.Annotations[outputAnnotation] == outputJSONOnly {
		return checkOutputContract(cmd)
	}
	formats := outputFormats(f)
	if formats == nil || slices.Contains(formats, f.Value.String()) {
		return nil
	}
	named := outputFormatWord.FindAllString(outputFormatUsage.FindStringSubmatch(f.Usage)[1], -1)
	return fmt.Errorf("unsupported output format %q (want %s)", f.Value.String(), strings.Join(named, " or "))
}
