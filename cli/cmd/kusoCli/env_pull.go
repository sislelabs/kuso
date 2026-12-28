package kusoCli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	envPullEnv        string
	envPullOutput     string
	envPullProduction bool
	envPullYes        bool
	envPullForce      bool
)

const (
	envPullDefaultFile = ".env.local"
	envPullHeader      = "# Written by kuso env pull"
)

var envPullCmd = &cobra.Command{
	Use:   "pull <project> <service>",
	Short: "Write one environment's values to a local env file",
	Long: `Write every variable one environment of a service runs with, secrets and addon
connection values included, to a local env file (mode 0600), or print it.

Without --env it uses the service's only named environment, or staging when
there are several. Production needs --production and a confirmation, and so does
an environment that shares an addon with production.

-o takes a path, or json, shell or dotenv to print that format to stdout. A file
inside a git repository must be ignored by git, and a file this command did not
write is kept unless you pass --force.

Addon hosts in the values only resolve inside the cluster. To run the app
against them, use 'kuso dev', which opens tunnels and rewrites the hosts.

Needs secrets:read on the project (the project admin role). A scoped API token
is refused, and every read is in the audit log.`,
	Example: `  kuso env pull shop web --env staging
  kuso env pull shop web --env staging -o apps/web/.env.local
  eval "$(kuso env pull shop web --env staging -o shell)"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var render func(io.Writer, *kusoApi.ResolvedEnv) error
		switch strings.ToLower(envPullOutput) {
		case "json":
			render = func(_ io.Writer, e *kusoApi.ResolvedEnv) error { return jsonOut(envMap(e)) }
		case "shell":
			render = writeShellEnv
		case "dotenv":
			render = writeDotenv
		case "", "table", "yaml", "yml", "text", "wide":
			return fmt.Errorf("-o %q is not supported here; use json, shell, dotenv or a file path", envPullOutput)
		default:
			if err := checkEnvFileTarget(envPullOutput, envPullForce); err != nil {
				return err
			}
		}
		env, err := resolveEnvForLocalUse(args[0], args[1], resolveOpts{env: envPullEnv, production: envPullProduction, yes: envPullYes})
		if err != nil {
			return err
		}
		if render != nil {
			return render(cmd.OutOrStdout(), env)
		}
		if err := writeEnvFile(envPullOutput, args[0], args[1], env); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "[kuso] wrote %d variables to %s\n", len(env.Vars), envPullOutput)
		if len(addonHostsInValues(env)) > 0 {
			fmt.Fprintf(os.Stderr, "[kuso] addon hosts in it only resolve inside the cluster; run the app with: %s\n", devCommand(args[0], args[1], env, envPullProduction, envPullYes))
		}
		return nil
	},
}

// devCommand is the `kuso dev` line that runs with the values just
// pulled. It takes --production when the pull needed it: `--env production`
// alone is refused, and so is an env sharing production's addons.
func devCommand(project, service string, env *kusoApi.ResolvedEnv, production, yes bool) string {
	cmd := fmt.Sprintf("kuso dev %s %s", project, service)
	if env.Production {
		cmd += " --production"
	} else {
		cmd += " --env " + env.Name
		if production {
			cmd += " --production"
		}
	}
	if (env.Production || production) && yes {
		cmd += " --yes"
	}
	return cmd + " -- <command>"
}

func envMap(e *kusoApi.ResolvedEnv) map[string]string {
	out := make(map[string]string, len(e.Vars))
	for _, v := range e.Vars {
		out[v.Name] = v.Value
	}
	return out
}

var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func writeShellEnv(w io.Writer, e *kusoApi.ResolvedEnv) error {
	for _, v := range e.Vars {
		if !shellName.MatchString(v.Name) {
			fmt.Fprintf(os.Stderr, "[kuso] skipped %s: not a shell variable name\n", v.Name)
			continue
		}
		if unsafeLocalName(v) {
			fmt.Fprintf(os.Stderr, "[kuso] skipped %s: it would change how programs in your shell run\n", v.Name)
			continue
		}
		if _, err := fmt.Fprintf(w, "export %s='%s'\n", v.Name, strings.ReplaceAll(v.Value, "'", `'\''`)); err != nil {
			return err
		}
	}
	return nil
}

// plainDotenv is a value that needs no quotes, also when a shell sources the
// file: "&" would start what follows it, and zsh expands "=" at the start or
// after a colon.
var plainDotenv = regexp.MustCompile(`^([A-Za-z0-9_./@%+,?-]=*|:)*$`)

var dotenvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// dotenvValue quotes a value so that sourcing the file with a shell sets it
// and never runs any of it. Hence no backticks, although Node reads those.
func dotenvValue(v string) string {
	switch {
	case plainDotenv.MatchString(v):
		return v
	case !strings.Contains(v, "'"):
		return "'" + v + "'"
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(v) + `"`
}

// dotenvMisread reports a value that some dotenv readers don't read back from
// what dotenvValue writes: they disagree on backslashes, and Node undoes no
// escape in double quotes.
func dotenvMisread(v string) bool {
	if strings.Contains(v, "\r") {
		return true
	}
	if strings.Contains(v, "'") {
		return strings.ContainsAny(v, "\\\"$`")
	}
	return strings.HasSuffix(v, `\`) || strings.Contains(v, `\\`)
}

func writeDotenv(w io.Writer, e *kusoApi.ResolvedEnv) error {
	var dollars, tricky []string
	for _, v := range e.Vars {
		if !dotenvName.MatchString(v.Name) {
			fmt.Fprintf(os.Stderr, "[kuso] skipped %q: not a variable name an env file can hold\n", v.Name)
			continue
		}
		if strings.Contains(v.Value, "$") {
			dollars = append(dollars, v.Name)
		}
		if dotenvMisread(v.Value) {
			tricky = append(tricky, v.Name)
		}
		if _, err := fmt.Fprintf(w, "%s=%s\n", v.Name, dotenvValue(v.Value)); err != nil {
			return err
		}
	}
	if len(tricky) > 0 {
		fmt.Fprintf(os.Stderr, "[kuso] %s: dotenv tools may misread the quotes or backslashes in this value. A shell reads it right; for the exact value use -o shell or -o json. kuso dev is not affected\n", strings.Join(tricky, ", "))
	}
	if len(dollars) > 0 {
		fmt.Fprintf(os.Stderr, "[kuso] %s contain $; tools that expand variables in env files (Next.js) read them differently. kuso dev is not affected\n", strings.Join(dollars, ", "))
	}
	return nil
}

// checkEnvFileTarget refuses to leave secrets where git would pick them up
// and to replace a file kuso did not write.
func checkEnvFileTarget(path string, force bool) error {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("directory %s does not exist", dir)
	}
	if force {
		return nil
	}
	if cur, err := os.ReadFile(path); err == nil {
		if !strings.HasPrefix(string(cur), envPullHeader) {
			return fmt.Errorf("%s exists and was not written by kuso env pull; pass --force to replace it", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	inRepo, err := gitSucceeds(dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[kuso] could not run git, so nothing checked that %s is ignored\n", path)
		return nil
	}
	if !inRepo {
		return nil
	}
	ignored, err := gitSucceeds(dir, "check-ignore", "-q", "--", base)
	if err != nil {
		return fmt.Errorf("check that git ignores %s: %w", path, err)
	}
	if !ignored {
		return fmt.Errorf("git does not ignore %s, so these secrets could be committed; add %s to .gitignore or pass --force", path, base)
	}
	return nil
}

// gitSucceeds is whether git exited 0; err means it could not run.
func gitSucceeds(dir string, args ...string) (bool, error) {
	err := exec.Command("git", append([]string{"-C", dir}, args...)...).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return false, nil
	}
	return err == nil, err
}

// writeEnvFile replaces path in one step, so its mode is 0600 from the
// start and a symlink is replaced rather than followed.
func writeEnvFile(path, project, service string, env *kusoApi.ResolvedEnv) (err error) {
	// The temp name extends the real one, so an ".env*" ignore covers it.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if _, err = fmt.Fprintf(f, "%s: %s/%s, environment %s. Contains secrets; do not commit.\n", envPullHeader, project, service, env.Name); err != nil {
		return err
	}
	if err = writeDotenv(f, env); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func init() {
	envCmd.AddCommand(envPullCmd)
	f := envPullCmd.Flags()
	f.StringVar(&envPullEnv, "env", "", "`environment` to read (default: the only named one, or staging)")
	f.StringVarP(&envPullOutput, "output", "o", envPullDefaultFile, "file to write, or json, shell or dotenv for stdout")
	f.BoolVar(&envPullProduction, "production", false, "allow production values (asks for confirmation)")
	f.BoolVarP(&envPullYes, "yes", "y", false, "skip the --production confirmation")
	f.BoolVar(&envPullForce, "force", false, "write even when git doesn't ignore the file or kuso didn't create it")
}
