package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
)

// execTarget names the pod a command runs in.
type execTarget struct {
	project, service, env, pod, container string
}

var (
	execFlags execTarget
	execStdin bool
)

var execCmd = &cobra.Command{
	Use:   "exec <project> <service> -- <command> [args...]",
	Short: "Run one command in a service's running pod and exit with its code",
	Long: `Runs a command in one of the pods backing a service, without a terminal:
stdout and stderr stay separate and kuso exits with the command's exit code.
The command is run as given, with no shell; use 'sh -c' for pipes and
variables. Its processes get no signal when you interrupt kuso, nor when
the connection drops (a kuso-server restart): then kuso exits 255 and the
command may still be running, so check before running it again.

Like 'kuso shell' it goes through the kuso server, needs the admin role on
the project and is audit-logged. An API token needs full access to the
project; one limited to environments works only with --env naming one of
them, and not where that environment uses a production addon (as with
'kuso run'). For a one-off task in a fresh pod use 'kuso run'.`,
	Example: `  kuso exec shop web -- ls -la /app
  kuso exec shop web --env staging -- sh -c 'env | sort'
  kuso exec shop web -i -- sh -c 'cat > /tmp/in.csv' < in.csv`,
	Args: cobra.MinimumNArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if cmd.ArgsLenAtDash() != 2 {
			return fmt.Errorf("put the command after --: kuso exec <project> <service> -- <command>")
		}
		t := execFlags
		t.project, t.service = args[0], args[1]
		var in io.Reader
		if execStdin {
			in = os.Stdin
		}
		code, err := runExec(t, args[2:], in, os.Stdout, os.Stderr)
		if err != nil {
			return fmt.Errorf("exec: %w", err)
		}
		if code != 0 {
			return childExitError(code)
		}
		return nil
	},
}

// runExec runs command through the server's exec socket. err is set when
// the command's own exit code isn't known.
func runExec(t execTarget, command []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if api == nil {
		return 0, errors.New("not logged in; run 'kuso login' first")
	}
	base, tok := api.BaseURL(), api.BearerToken()
	if base == "" || tok == "" {
		return 0, errors.New("no API URL or token; run 'kuso login' first")
	}
	target, err := podSocketURL(base, "exec", t)
	if err != nil {
		return 0, err
	}
	conn, resp, err := wsDialer([]string{"kuso.bearer", tok}).Dial(target, wsHeader())
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			msg := strings.TrimSpace(errEnvelopeMessage(string(body)))
			if msg == "" || strings.Contains(msg, "<html") {
				msg = resp.Status
			}
			if resp.StatusCode == 404 {
				msg += " (the server may predate 'kuso exec')"
			}
			return 0, errors.New(msg)
		}
		return 0, fmt.Errorf("ws connect: %w", err)
	}
	defer conn.Close()
	if resp != nil {
		t.pod = resp.Header.Get("X-Kuso-Exec-Pod")
	}

	first, err := json.Marshal(map[string]any{"command": command, "stdin": stdin != nil})
	if err != nil {
		return 0, err
	}
	if err := conn.WriteMessage(websocket.TextMessage, first); err != nil {
		return 0, err
	}
	stdinErr := make(chan error, 1)
	if stdin != nil {
		go func() {
			err := sendStdin(conn, stdin)
			stdinErr <- err
			if err != nil {
				_ = conn.Close()
			}
		}()
	}
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			select {
			case serr := <-stdinErr:
				if serr != nil {
					return 0, serr
				}
			default:
			}
			return 0, execOutcomeUnknown(t, "the connection to kuso-server dropped before the command finished ("+err.Error()+")")
		}
		if mt == websocket.TextMessage {
			var res struct {
				ExitCode     *int   `json:"exitCode"`
				Error        string `json:"error"`
				MayBeRunning bool   `json:"mayBeRunning"`
			}
			if err := json.Unmarshal(data, &res); err != nil {
				return 0, fmt.Errorf("decode result: %w", err)
			}
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
			if res.ExitCode == nil {
				if res.Error == "" {
					res.Error = "no exit code"
				}
				if res.MayBeRunning {
					return 0, execOutcomeUnknown(t, res.Error)
				}
				return 0, errors.New(res.Error)
			}
			return *res.ExitCode, nil
		}
		if len(data) == 0 {
			continue
		}
		w := stdout
		if data[0] == 2 {
			w = stderr
		}
		if _, err := w.Write(data[1:]); err != nil {
			return 0, err
		}
	}
}

// execUnknownExit is the exit code when the command's end wasn't seen, the
// way ssh exits 255 for a lost connection: not a failure to re-run on.
const execUnknownExit = 255

// execOutcomeUnknown: a non-TTY exec isn't stopped with its stream, so the
// command may still be running and re-running it could run it twice.
func execOutcomeUnknown(t execTarget, why string) error {
	where, flags := "the pod", ""
	if t.env != "" && t.env != "production" {
		flags = " --env " + t.env
	}
	check := fmt.Sprintf("kuso service pods %s %s%s", t.project, t.service, flags)
	if t.pod != "" {
		where = "pod " + t.pod
		check = fmt.Sprintf("kuso exec %s %s%s --pod %s -- ps", t.project, t.service, flags, t.pod) + "' or '" + check
	}
	return &exitError{code: execUnknownExit, msg: fmt.Sprintf("%s. The command may still be running in %s: check with '%s' before running it again. For a job that must outlive a kuso-server restart, use 'kuso run'.", why, where, check)}
}

// sendStdin streams r as binary frames and ends with the EOF frame. A read
// error is returned instead of ending stdin: the command would take what
// arrived so far for the whole input.
func sendStdin(conn *websocket.Conn, r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				// The command may have finished without reading its input;
				// the result frame says.
				return nil
			}
		}
		if err == io.EOF {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"eof":true}`))
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func addExecTargetFlags(c *cobra.Command, t *execTarget) {
	c.Flags().StringVar(&t.env, "env", "production", "environment (production|preview-pr-N|<custom>)")
	c.Flags().StringVar(&t.pod, "pod", "", "pod name (defaults to the first Ready pod)")
	c.Flags().StringVarP(&t.container, "container", "c", "", "container name (defaults to first)")
}

func init() {
	rootCmd.AddCommand(execCmd)
	addExecTargetFlags(execCmd, &execFlags)
	execCmd.Flags().BoolVarP(&execStdin, "stdin", "i", false, "pass stdin to the command")
}
