package kusoCli

import (
	"fmt"
	"regexp"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const flagValuesGuarded = "kuso.flag-values-guarded"

// dashValueFlags take values that may start with a dash: argv words, shell
// lines, request bodies, filters.
var dashValueFlags = map[string]bool{
	"command": true, "cmd": true, "release-cmd": true, "static-build-cmd": true,
	"data": true, "jq": true, "query": true, "value": true,
}

// flagLike is a value a string flag swallowed from the next word: `--bucket
// --help` set the bucket to "--help", `login --code --help` sent "--help" as
// the code.
var flagLike = regexp.MustCompile(`^(--[A-Za-z]|-[A-Za-z]$)`)

// guardFlagValues makes every command refuse a string flag whose value looks
// like another flag.
func guardFlagValues(c *cobra.Command) {
	if c.Runnable() && c.Annotations[flagValuesGuarded] == "" {
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[flagValuesGuarded] = "1"
		preE, pre := c.PreRunE, c.PreRun
		c.PreRun = nil
		c.PreRunE = func(cmd *cobra.Command, args []string) error {
			if err := checkFlagValues(cmd.Flags()); err != nil {
				return err
			}
			if err := checkOutputFormat(cmd); err != nil {
				return err
			}
			if preE != nil {
				return preE(cmd, args)
			}
			if pre != nil {
				pre(cmd, args)
			}
			return nil
		}
	}
	for _, sub := range c.Commands() {
		guardFlagValues(sub)
	}
}

func checkFlagValues(fs *pflag.FlagSet) error {
	var err error
	fs.VisitAll(func(f *pflag.Flag) {
		if err != nil || !f.Changed || dashValueFlags[f.Name] {
			return
		}
		var vals []string
		switch f.Value.Type() {
		case "string":
			vals = []string{f.Value.String()}
		case "stringSlice", "stringArray":
			if sv, ok := f.Value.(pflag.SliceValue); ok {
				vals = sv.GetSlice()
			}
		}
		for _, v := range vals {
			if flagLike.MatchString(v) {
				err = fmt.Errorf("--%s got %q, which is a flag, not a value: put the value for --%s right after it", f.Name, v, f.Name)
				return
			}
		}
	})
	return err
}
