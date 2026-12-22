package kusoCli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Every command without a JSON renderer of its own gets -o json from here:
// its text becomes "message" and the API's answer becomes "result", so a
// script never has to scrape an id out of prose.
//
// Commands that stream, open a session, or write raw content to stdout
// keep their output as is.
var noGenericOutput = map[string]bool{
	"kuso api":                    true,
	"kuso addon-backup download":  true,
	"kuso backup":                 true,
	"kuso backup keys decrypt":    true,
	"kuso backup keys export":     true,
	"kuso backup keys keygen":     true,
	"kuso backup state download":  true,
	"kuso completion":             true,
	"kuso db connect":             true,
	"kuso db port-forward":        true,
	"kuso help":                   true,
	"kuso import compose":         true,
	"kuso logs":                   true, // renders its own
	"kuso mcp":                    true,
	"kuso project export":         true,
	"kuso project export-archive": true,
	"kuso shell":                  true,
}

const outputGeneric = "generic"

type commandResult struct {
	OK      bool   `json:"ok"`
	Command string `json:"command"`
	Message string `json:"message,omitempty"`
	// Deferred is set when the server took the change without making it:
	// "change_request" (an admin has to approve it) or "recycle_bin".
	Deferred string `json:"deferred,omitempty"`
	// Notes is what the command wrote to stderr: warnings and progress.
	Notes  string `json:"notes,omitempty"`
	Result any    `json:"result,omitempty"`
}

type commandError struct {
	OK        bool   `json:"ok"`
	Command   string `json:"command,omitempty"`
	Error     string `json:"error"`
	Code      string `json:"code,omitempty"`
	Status    int    `json:"status,omitempty"`
	RequestID string `json:"requestId,omitempty"`
	ExitCode  int    `json:"exitCode,omitempty"`
	Message   string `json:"message,omitempty"`
	Notes     string `json:"notes,omitempty"`
	Result    any    `json:"result,omitempty"`
}

// apiError is a non-2xx API answer. Error() is the one-line text every
// command prints; the fields feed the JSON error.
type apiError struct {
	msg       string
	status    int
	code      string
	requestID string
}

func (e *apiError) Error() string { return e.msg }

func newAPIError(status int, body string) *apiError {
	var env struct {
		Code      string `json:"code"`
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal([]byte(body), &env)
	return &apiError{msg: apiErrorMessage(status, body), status: status, code: cmp.Or(env.Code, statusCode(status)), requestID: env.RequestID}
}

// statusCode is the code of an answer whose body carries none, such as the
// ingress's HTML 502 during a server roll. Mirrors kuso-mcp's statusCode
// (mcp/internal/kusoclient/client.go).
func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGone:
		return "gone"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnprocessableEntity:
		return "invalid"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "unavailable"
	}
	if status >= 500 {
		return "internal"
	}
	return "error"
}

// capturedError carries what a command had printed, and the API's answer,
// when it failed under -o json.
type capturedError struct {
	err    error
	text   string
	notes  string
	result any
}

func (e *capturedError) Error() string { return e.err.Error() }
func (e *capturedError) Unwrap() error { return e.err }

// writeJSONError prints err the way -o json promises: one JSON object.
func writeJSONError(w io.Writer, command string, err error) {
	out := commandError{Command: command, Error: err.Error()}
	var ce *capturedError
	if errors.As(err, &ce) {
		out.Message, out.Notes, out.Result = ce.text, ce.notes, ce.result
	}
	var xe *exitError
	if errors.As(err, &xe) {
		out.ExitCode, out.Code = exitCodeOf(err), "command_failed"
	}
	var child childExitError
	if errors.As(err, &child) {
		out.ExitCode, out.Code = int(child), "command_failed"
	}
	out.Code = cmp.Or(errorCode(err), out.Code)
	var ae *apiError
	if errors.As(err, &ae) {
		out.Code, out.Status, out.RequestID = cmp.Or(ae.code, out.Code), ae.status, ae.requestID
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if f, ok := w.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		enc.SetIndent("", "  ")
	}
	_ = enc.Encode(out)
}

// errorCode is the code of an error that has no API answer behind it.
func errorCode(err error) string {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		return coded.ErrorCode()
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return "timeout"
		}
		return "network_error"
	}
	if errors.Is(err, errPollTimeout) {
		return "timeout"
	}
	return ""
}

// wantsJSON reports whether the command line asked for JSON, also when the
// command never got as far as parsing its flags.
func wantsJSON(cmd *cobra.Command, args []string) bool {
	if cmd != nil {
		if f := cmd.Flags().Lookup("output"); f != nil && f.Changed {
			return f.Value.String() == "json"
		}
	}
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "-ojson", a == "-o=json", a == "--output=json":
			return true
		case (a == "-o" || a == "--output") && i+1 < len(args):
			return args[i+1] == "json"
		}
	}
	return false
}

// addGenericOutput gives c -o json when nothing else does.
func addGenericOutput(c *cobra.Command) {
	if !c.Runnable() || c.Annotations[groupOnly] != "" || noGenericOutput[c.CommandPath()] || c.Annotations[genericWrapped] != "" {
		return
	}
	has := c.Flags().Lookup("output") != nil || c.PersistentFlags().Lookup("output") != nil || c.InheritedFlags().Lookup("output") != nil
	if has && c.Annotations[outputAnnotation] != outputGeneric {
		return
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	if !has {
		if c.Flags().ShorthandLookup("o") != nil || c.InheritedFlags().ShorthandLookup("o") != nil {
			c.Flags().String("output", "text", "output format [text, json]")
		} else {
			c.Flags().StringP("output", "o", "text", "output format [text, json]")
		}
	}
	c.Annotations[genericWrapped] = "1"
	orig := c.RunE
	if orig == nil {
		run := c.Run
		orig = func(cmd *cobra.Command, args []string) error { run(cmd, args); return nil }
	}
	c.RunE = func(cmd *cobra.Command, args []string) error {
		switch v := cmd.Flags().Lookup("output").Value.String(); v {
		case "json":
			return runAsJSON(cmd, args, orig)
		case "text", "table", "":
			return orig(cmd, args)
		default:
			return fmt.Errorf("unsupported output format %q (want text or json)", v)
		}
	}
}

const genericWrapped = "kuso.output-generic"

// runAsJSON runs a text command with stdout captured and prints one JSON
// object instead. Prompts are off: the caller is a program.
func runAsJSON(cmd *cobra.Command, args []string, run func(*cobra.Command, []string) error) error {
	var mutation, read []byte
	if api != nil {
		api.OnResponse = func(method string, status int, body []byte) {
			if status >= 300 || !json.Valid(body) {
				return
			}
			if method == http.MethodGet {
				read = append([]byte(nil), body...)
			} else {
				mutation = append([]byte(nil), body...)
			}
		}
		defer func() { api.OnResponse = nil }()
	}
	tty := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	defer func() { stdinIsTTYFn = tty }()

	jsonResult = nil
	text, notes, err := grabOutput(func() error { return run(cmd, args) })
	text, notes = strings.TrimSpace(text), strings.TrimSpace(notes)
	body := mutation
	if body == nil {
		body = read
	}
	var result any
	if body != nil {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if dec.Decode(&result) == nil {
			unwrapSQLNullsDeep(result)
			result = slimJSON(pruneResult("", result, text))
		}
	}
	if jsonResult != nil {
		result = jsonResult
	}
	if err != nil {
		return &capturedError{err: err, text: text, notes: notes, result: result}
	}
	return jsonOut(commandResult{OK: true, Command: cmd.CommandPath(), Message: text, Notes: notes, Result: result})
}

// unwrapSQLNullsDeep is unwrapSQLNulls on every object inside v.
func unwrapSQLNullsDeep(v any) {
	switch t := v.(type) {
	case map[string]any:
		unwrapSQLNulls(t)
		for _, e := range t {
			unwrapSQLNullsDeep(e)
		}
	case []any:
		for _, e := range t {
			unwrapSQLNullsDeep(e)
		}
	}
}

// jsonResult replaces the API's answer as "result" when a command knows a
// better one, e.g. how the run it followed ended.
var jsonResult any

// grabOutput runs fn and returns what it wrote to stdout and stderr.
func grabOutput(fn func() error) (stdout, stderr string, err error) {
	stderr, err = grab(&os.Stderr, func() error {
		var runErr error
		stdout, runErr = grab(&os.Stdout, fn)
		return runErr
	})
	return stdout, stderr, err
}

func grabStdout(fn func() error) (string, error) { return grab(&os.Stdout, fn) }

func grab(f **os.File, fn func() error) (string, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return "", fmt.Errorf("capture output: %w", err)
	}
	orig := *f
	*f = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	runErr := func() error {
		defer func() {
			*f = orig
			_ = w.Close()
		}()
		return fn()
	}()
	return <-done, runErr
}

var secretKeyRe = regexp.MustCompile(`(?i)(password|passwd|passphrase|secret|token|dsn|api_?key|private_?key|credential|authorization|recovery_?codes?)`)

// pruneResult drops noise (managedFields) and hides secret values the
// command's own text did not print. key is the map key v was found under.
func pruneResult(key string, v any, text string) any {
	switch t := v.(type) {
	case map[string]any:
		_, hasName := t["name"]
		for k, e := range t {
			if k == "managedFields" {
				delete(t, k)
				continue
			}
			if s, ok := e.(string); ok && s != "" && k == "value" && hasName && !strings.Contains(text, s) {
				t[k] = "***"
				continue
			}
			t[k] = pruneResult(k, e, text)
		}
		return t
	case []any:
		for i := range t {
			t[i] = pruneResult(key, t[i], text)
		}
		return t
	case string:
		if t != "" && secretKeyRe.MatchString(key) && !strings.HasSuffix(key, "Name") && !strings.HasSuffix(key, "Ref") && !strings.Contains(text, t) {
			return "***"
		}
	}
	return v
}
