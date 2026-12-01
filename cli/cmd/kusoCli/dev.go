package kusoCli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

var (
	devEnv        string
	devProduction bool
	devYes        bool
	devNoTunnels  bool
	devExecVars   bool
)

var devCmd = &cobra.Command{
	Use:   "dev <project> <service> -- <command> [args...]",
	Short: "Run a local command with a service's environment and tunnels to its addons",
	Long: `Run a command on this machine with every variable one environment of a service
runs with. Addon hosts in the values (Postgres, Redis, MongoDB, MySQL, S3,
ClickHouse, NATS, RabbitMQ, ...) are replaced with local ports that tunnel to the
addon through the kuso server, so nothing is exposed publicly. Nothing is written
to disk, and the tunnels close when the command exits.

Without --env it uses the service's only named environment, or staging when
there are several. Production needs --production and a confirmation, and so does
an environment that shares an addon with production.

PORT keeps its local value when you have one set. Variables that make programs
load code (NODE_OPTIONS, LD_PRELOAD, PATH, ...) are skipped unless you pass
--exec-vars, because anyone who can edit the environment would be running code on
this machine.

A dropped tunnel reconnects on the app's next connection. Ctrl-C, SIGTERM and
SIGHUP reach the command, and kuso exits with its exit code.

Project admins get every value and a tunnel to every addon of the project.
Project editors get the connection values of addons that belong to a
non-production environment, and tunnels to those. Someone limited to environments, or a
full-access token limited to them, gets the values and addons that are that
environment's own. The variables left out are named, so set them locally. The
instance's shared database servers need an instance admin. Reads and tunnels are
in the audit log.`,
	Example: `  kuso dev shop web --env staging -- pnpm dev
  kuso dev shop api -- go run ./cmd/api
  kuso dev shop api --env staging -- pnpm drizzle-kit push`,
	Args: func(cmd *cobra.Command, args []string) error {
		if cmd.ArgsLenAtDash() != 2 || len(args) < 3 {
			return errors.New("expected <project> <service> -- <command>")
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		bin, err := exec.LookPath(args[2])
		if err != nil {
			return err
		}
		env, err := resolveEnvForLocalUse(args[0], args[1], resolveOpts{env: devEnv, production: devProduction, yes: devYes})
		if err != nil {
			return err
		}
		return runDev(cmd.Context(), env, bin, args[2:], devNoTunnels, devExecVars)
	},
}

// childExitError carries the command's exit code out to main.
type childExitError int

func (e childExitError) Error() string { return fmt.Sprintf("command exited with %d", int(e)) }

func runDev(ctx context.Context, env *kusoApi.ResolvedEnv, bin string, argv []string, noTunnels, execVars bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Caught before any tunnel opens, so a Ctrl-C here still tears down.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	vals := envMap(env)
	if !noTunnels {
		ts := &tunnelSet{ctx: ctx, tok: api.BearerToken(), open: map[tunnelKey]net.Listener{}}
		defer ts.close()
		// Deferred after close, so it runs first: the streams must end
		// for close to return.
		defer cancel()
		var notes []string
		var err error
		if vals, notes, err = rewriteForLocal(env, ts.listen); err != nil {
			return err
		}
		if err := ts.start(); err != nil {
			return err
		}
		for _, n := range notes {
			fmt.Fprintln(os.Stderr, "[kuso] "+n)
		}
	}

	child := exec.Command(bin, argv[1:]...)
	child.Args[0] = argv[0]
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = mergeLocalEnv(os.Environ(), env, vals, execVars)
	interactive := stdinIsTerminal()
	prepareChild(child, interactive)
	select {
	case <-sigs:
		return childExitError(130)
	default:
	}
	if err := child.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	var kill <-chan time.Time
	for {
		select {
		case err := <-done:
			return childResult(child, err)
		case s := <-sigs:
			// The terminal already sent Ctrl-C to the command too;
			// repeating it would make many tools skip their cleanup.
			if s == os.Interrupt && interactive {
				continue
			}
			signalChild(child, s, interactive)
			if s != os.Interrupt && kill == nil {
				kill = time.After(devKillGrace)
			}
		case <-kill:
			fmt.Fprintln(os.Stderr, "[kuso] the command did not stop; killing it")
			signalChild(child, syscall.SIGKILL, interactive)
		}
	}
}

// devKillGrace is how long the command gets to stop after SIGTERM/SIGHUP.
var devKillGrace = 10 * time.Second

func childResult(child *exec.Cmd, err error) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return err
	}
	if code := ee.ExitCode(); code > 0 {
		return childExitError(code)
	}
	return childExitError(childSignalCode(child))
}

// localOnlyNames describe this machine or the user's session.
var localOnlyNames = []string{"HOME", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "TMPDIR", "TERM", "HOSTNAME", "SSH_AUTH_SOCK"}

// unsafeLocalName reports a variable that would change how local programs
// run rather than configure the app.
func unsafeLocalName(v kusoApi.ResolvedEnvVar) bool {
	n := strings.ToUpper(v.Name)
	return v.Exec || strings.HasPrefix(n, "DYLD_") || strings.HasPrefix(n, "KUSO_") || slices.Contains(localOnlyNames, n)
}

// mergeLocalEnv lays the environment's values over the local ones.
func mergeLocalEnv(local []string, env *kusoApi.ResolvedEnv, vals map[string]string, execVars bool) []string {
	set := map[string]string{}
	for _, kv := range local {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			set[k] = v
		}
	}
	var skipped []string
	for _, v := range env.Vars {
		if v.Source == "kuso" {
			if _, ok := set[v.Name]; ok {
				continue
			}
		}
		if unsafeLocalName(v) && (!v.Exec || !execVars) {
			skipped = append(skipped, v.Name)
			continue
		}
		set[v.Name] = vals[v.Name]
	}
	if len(skipped) > 0 {
		fmt.Fprintf(os.Stderr, "[kuso] skipped, they change how local programs run: %s\n", strings.Join(skipped, ", "))
	}
	out := make([]string, 0, len(set))
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// tunnelSet is one command's tunnels: local listeners that stay up for the
// command's lifetime, each connection on its own stream.
type tunnelSet struct {
	ctx  context.Context
	tok  string
	open map[tunnelKey]net.Listener
	wg   sync.WaitGroup
}

func (s *tunnelSet) listen(k tunnelKey) (int, error) {
	ln, ok := s.open[k]
	if !ok {
		var err error
		if ln, err = net.Listen("tcp", net.JoinHostPort(loopback, "0")); err != nil {
			return 0, fmt.Errorf("local listen: %w", err)
		}
		s.open[k] = ln
	}
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// start checks every endpoint once, then serves. A refusal is fatal (the
// app would only fail later and less clearly); an addon that is down is not.
func (s *tunnelSet) start() error {
	keys := make([]tunnelKey, 0, len(s.open))
	for k := range s.open {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	if len(keys) == 0 {
		return nil
	}
	if s.tok == "" {
		return fmt.Errorf("no bearer token; run 'kuso login' first")
	}
	urls := make([]string, len(keys))
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		u, err := buildPortForwardURL(k)
		if err != nil {
			return err
		}
		urls[i] = u
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			defer cancel()
			ws, err := dialTunnelOnce(ctx, u, s.tok)
			if err != nil {
				errs[i] = err
				return
			}
			_ = ws.Close()
		})
	}
	wg.Wait()
	for i, k := range keys {
		label := k.Addon
		if k.Target != "" && k.Target != k.Project+"-"+k.Addon {
			label += " (" + k.Target + ")"
		}
		var refused *tunnelRefusedError
		if errors.As(errs[i], &refused) {
			return fmt.Errorf("tunnel to addon %s: %w (use --no-tunnels to run without tunnels)", label, errs[i])
		}
		state := ""
		if errs[i] != nil {
			state = ", not reachable yet: " + errs[i].Error()
		}
		ln := s.open[k]
		fmt.Fprintf(os.Stderr, "[kuso] %s -> %s%s\n", label, ln.Addr(), state)
		s.wg.Go(func() {
			if err := serveTunnel(s.ctx, ln, urls[i], s.tok); err != nil {
				fmt.Fprintf(os.Stderr, "[kuso] tunnel to %s stopped: %v\n", label, err)
			}
		})
	}
	return nil
}

func (s *tunnelSet) close() {
	for _, ln := range s.open {
		_ = ln.Close()
	}
	s.wg.Wait()
}

func init() {
	f := devCmd.Flags()
	f.StringVar(&devEnv, "env", "", "`environment` to use (default: the only named one, or staging)")
	f.BoolVar(&devProduction, "production", false, "allow production values and addons (asks for confirmation)")
	f.BoolVarP(&devYes, "yes", "y", false, "skip the --production confirmation")
	f.BoolVar(&devNoTunnels, "no-tunnels", false, "don't open tunnels or rewrite addon hosts")
	f.BoolVar(&devExecVars, "exec-vars", false, "also pass variables that make programs load code, such as NODE_OPTIONS")
	rootCmd.AddCommand(devCmd)
}
