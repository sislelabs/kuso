package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"kuso/pkg/kusoApi"

	"github.com/spf13/cobra"
)

//	kuso environment overrides <project> <service> --env X
//	kuso environment override <project> <service> --env X [--keep g] [--set field=value] [--unset-vars A,B] [--build-arg K=V]
//	kuso environment reset <project> <service> --env X <field>... | --all

var (
	envOverridesEnv    string
	envOverridesOutput string

	envOverrideEnv       string
	envOverrideKeep      []string
	envOverrideSet       []string
	envOverrideUnsetVars []string
	envOverrideBuildArgs []string
	envOverrideOutput    string

	envResetEnv    string
	envResetAll    bool
	envResetYes    bool
	envResetOutput string
)

var environmentOverridesCmd = &cobra.Command{
	Use:     "overrides <project> <service>",
	Short:   "Show which settings an environment takes from production and which it keeps",
	Example: `  kuso environment overrides shop web --env staging`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envOverridesOutput); err != nil {
			return err
		}
		resp, err := api.GetEnvOverrides(args[0], args[1], envOverridesEnv)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get overrides: %w", err)
		}
		return printEnvOverrides(resp.Body(), envOverridesOutput)
	},
}

var environmentOverrideCmd = &cobra.Command{
	Use:   "override <project> <service>",
	Short: "Keep settings of one environment when production changes",
	Long: `Keep some settings of one environment as its own, so changes to the service
stop reaching it. --keep holds a setting at its current value; --set gives it a
new one. A setting is one of: files, scale, resources, requestLimits,
securityContext, sleep, stopped, placement, command, port, healthcheck,
release, snapshot, volumes, egress, internal, subscriptions.

--set takes an environment field and a value (JSON, or plain text), for
example replicaCount=1 or sleep='{"enabled":true}'. Fields it accepts:
replicaCount, autoscaling, port, command, resources, sleep, stopped, internal,
privateEgress, platformApiEgress, release, snapshotBeforeDeploy, healthcheck,
tcpLiveness.

--unset-vars lists variables this environment does not get, whether they come
from the service, a shared secret or an addon; its pods, crons, runs and release
hook start without them. A value set for this environment alone still applies.
--build-arg gives the build args only its builds use. Each replaces the old list.
Production and previews can't be overridden. 'kuso environment reset' undoes it.`,
	Example: `  kuso environment override shop web --env staging --set replicaCount=1 --keep sleep
  kuso environment override shop web --env staging --unset-vars STRIPE_LIVE_KEY`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envOverrideOutput); err != nil {
			return err
		}
		req, err := envOverrideRequest(envOverrideKeep, envOverrideSet,
			cmd.Flags().Changed("unset-vars"), envOverrideUnsetVars,
			cmd.Flags().Changed("build-arg"), envOverrideBuildArgs)
		if err != nil {
			return err
		}
		return patchEnvOverrides(args[0], args[1], envOverrideEnv, envOverrideOutput, req)
	},
}

var environmentResetCmd = &cobra.Command{
	Use:   "reset <project> <service> [setting...]",
	Short: "Make settings of one environment follow production again",
	Long: `Put settings of one environment back to the service's values, so later
changes reach it again. --all resets every setting and drops its unset
variables and build args. Pods restart if a value changes.`,
	Example: `  kuso environment reset shop web --env staging scale sleep
  kuso environment reset shop web --env staging --all`,
	Args: cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := checkAccessOutput(envResetOutput); err != nil {
			return err
		}
		req := kusoApi.PatchEnvOverridesRequest{Reset: args[2:]}
		if envResetAll {
			if len(args) > 2 {
				return fmt.Errorf("--all resets every setting; don't name any")
			}
			resp, err := api.GetEnvOverrides(args[0], args[1], envResetEnv)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("get overrides: %w", err)
			}
			var cur kusoApi.EnvOverrides
			if err := json.Unmarshal(resp.Body(), &cur); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			req = envResetAllRequest(cur)
		} else if len(req.Reset) == 0 {
			return fmt.Errorf("name the settings to reset, or pass --all")
		}
		if err := confirmDestructive(envResetYes,
			fmt.Sprintf("Reset %s of %s/%s env %s to production's values? Its pods restart if a value changes.",
				strings.Join(req.Reset, ", "), args[0], args[1], envResetEnv)); err != nil {
			return err
		}
		return patchEnvOverrides(args[0], args[1], envResetEnv, envResetOutput, req)
	},
}

func envResetAllRequest(cur kusoApi.EnvOverrides) kusoApi.PatchEnvOverridesRequest {
	req := kusoApi.PatchEnvOverridesRequest{VarsUnset: &[]string{}, BuildArgs: &map[string]string{}}
	for _, f := range cur.Fields {
		if f.Origin != "production" {
			req.Reset = append(req.Reset, f.Field)
		}
	}
	return req
}

func envOverrideRequest(keep, set []string, unsetChanged bool, unset []string, argsChanged bool, buildArgs []string) (kusoApi.PatchEnvOverridesRequest, error) {
	req := kusoApi.PatchEnvOverridesRequest{Pin: keep}
	for _, kv := range set {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return req, fmt.Errorf("--set %q: want field=value", kv)
		}
		if req.Set == nil {
			req.Set = map[string]json.RawMessage{}
		}
		if json.Valid([]byte(v)) {
			req.Set[k] = json.RawMessage(v)
		} else {
			b, _ := json.Marshal(v)
			req.Set[k] = b
		}
	}
	if unsetChanged {
		names := append([]string{}, unset...)
		req.VarsUnset = &names
	}
	if argsChanged {
		m := map[string]string{}
		for _, kv := range buildArgs {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return req, fmt.Errorf("--build-arg %q: want NAME=value", kv)
			}
			m[k] = v
		}
		req.BuildArgs = &m
	}
	if len(req.Pin) == 0 && req.Set == nil && req.VarsUnset == nil && req.BuildArgs == nil {
		return req, fmt.Errorf("nothing to change: pass --keep, --set, --unset-vars or --build-arg")
	}
	return req, nil
}

func patchEnvOverrides(project, service, env, output string, req kusoApi.PatchEnvOverridesRequest) error {
	resp, err := api.PatchEnvOverrides(project, service, env, req)
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("change overrides: %w", err)
	}
	if warn := resp.Header().Get("X-Kuso-Warning"); warn != "" {
		fmt.Fprintln(os.Stderr, "warning: "+warn)
	}
	return printEnvOverrides(resp.Body(), output)
}

func printEnvOverrides(body []byte, output string) error {
	var o kusoApi.EnvOverrides
	if err := json.Unmarshal(body, &o); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if output == "json" {
		return jsonOut(o)
	}
	fmt.Print(envOverridesLines(o))
	return nil
}

func envOverridesLines(o kusoApi.EnvOverrides) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s env %s\n", o.Service, o.Env)
	for _, f := range o.Fields {
		line := fmt.Sprintf("  %-16s %s", f.Field, f.Origin)
		if f.Origin != "production" {
			line += "  " + overrideValueLine(f.Value)
		}
		b.WriteString(line + "\n")
	}
	if len(o.PinnedVars) > 0 {
		fmt.Fprintf(&b, "variables set for this env only: %s\n", strings.Join(o.PinnedVars, ", "))
	}
	if len(o.VarsUnset) > 0 {
		fmt.Fprintf(&b, "service variables it does not get: %s\n", strings.Join(o.VarsUnset, ", "))
	}
	if len(o.BuildArgs) > 0 {
		keys := make([]string, 0, len(o.BuildArgs))
		for k := range o.BuildArgs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(&b, "build args of its own: %s\n", strings.Join(keys, ", "))
	}
	return b.String()
}

func overrideValueLine(v map[string]any) string {
	keys := make([]string, 0, len(v))
	for k, x := range v {
		if x != nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		raw, _ := json.Marshal(v[k])
		parts = append(parts, k+"="+string(raw))
	}
	return strings.Join(parts, " ")
}

func init() {
	environmentCmd.AddCommand(environmentOverridesCmd, environmentOverrideCmd, environmentResetCmd)

	const envHelp = "environment (staging, ...); production can't be overridden"
	environmentOverridesCmd.Flags().StringVar(&envOverridesEnv, "env", "", envHelp)
	environmentOverridesCmd.Flags().StringVarP(&envOverridesOutput, "output", "o", "table", "output format: table|json")
	_ = environmentOverridesCmd.MarkFlagRequired("env")

	environmentOverrideCmd.Flags().StringVar(&envOverrideEnv, "env", "", envHelp)
	environmentOverrideCmd.Flags().StringSliceVar(&envOverrideKeep, "keep", nil, "settings to keep at their current value")
	environmentOverrideCmd.Flags().StringArrayVar(&envOverrideSet, "set", nil, "field=value to give this environment (repeatable)")
	environmentOverrideCmd.Flags().StringSliceVar(&envOverrideUnsetVars, "unset-vars", nil, "service variables this environment does not get (replaces the list; empty clears it)")
	environmentOverrideCmd.Flags().StringArrayVar(&envOverrideBuildArgs, "build-arg", nil, "NAME=value build arg for this environment only (repeatable; replaces the list)")
	environmentOverrideCmd.Flags().StringVarP(&envOverrideOutput, "output", "o", "table", "output format: table|json")
	_ = environmentOverrideCmd.MarkFlagRequired("env")

	environmentResetCmd.Flags().StringVar(&envResetEnv, "env", "", envHelp)
	environmentResetCmd.Flags().BoolVar(&envResetAll, "all", false, "reset every setting, unset variable and build arg")
	environmentResetCmd.Flags().BoolVarP(&envResetYes, "yes", "y", false, "skip the confirmation prompt")
	environmentResetCmd.Flags().StringVarP(&envResetOutput, "output", "o", "table", "output format: table|json")
	_ = environmentResetCmd.MarkFlagRequired("env")
}
