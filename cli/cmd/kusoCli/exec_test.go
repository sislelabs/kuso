package kusoCli

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"kuso/pkg/kusoApi"
)

// fakeExec speaks the server's exec protocol, running the command on this
// machine. tamper, when set, replaces the command's stdout.
func fakeExec(t *testing.T, tamper func() []byte) *[][]string {
	t.Helper()
	var ran [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/ws/projects/shop/services/web/exec") {
			http.NotFound(w, r)
			return
		}
		c, err := (&websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var req struct {
			Command []string `json:"command"`
			Stdin   bool     `json:"stdin"`
		}
		_, first, err := c.ReadMessage()
		if err != nil || json.Unmarshal(first, &req) != nil {
			return
		}
		ran = append(ran, req.Command)
		var in bytes.Buffer
		for req.Stdin {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				break
			}
			in.Write(b)
		}
		cmd := exec.Command(req.Command[0], req.Command[1:]...)
		cmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1")
		var out, stderr bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = &in, &out, &stderr
		err = cmd.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			code = 127
		}
		if tamper != nil {
			code = 0
			out.Reset()
			out.Write(tamper())
		}
		for b := out.Bytes(); len(b) > 0; {
			n := min(len(b), 1000)
			_ = c.WriteMessage(websocket.BinaryMessage, append([]byte{1}, b[:n]...))
			b = b[n:]
		}
		if stderr.Len() > 0 {
			_ = c.WriteMessage(websocket.BinaryMessage, append([]byte{2}, stderr.Bytes()...))
		}
		b, _ := json.Marshal(map[string]int{"exitCode": code})
		_ = c.WriteMessage(websocket.TextMessage, b)
		_, _, _ = c.ReadMessage()
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api = nil })
	return &ran
}

var webTarget = execTarget{project: "shop", service: "web", env: "staging"}

func TestRunExec(t *testing.T) {
	fakeExec(t, nil)
	var out, stderr bytes.Buffer
	code, err := runExec(webTarget, []string{"sh", "-c", "cat; echo oops >&2; exit 3"}, strings.NewReader(strings.Repeat("x", 100_000)), &out, &stderr)
	if err != nil || code != 3 || out.Len() != 100_000 || stderr.String() != "oops\n" {
		t.Errorf("code %d, %d bytes, %q, %v", code, out.Len(), stderr.String(), err)
	}
	// A broken input must not look like a complete one.
	_, err = runExec(webTarget, []string{"cat"}, io.MultiReader(strings.NewReader("a"), badReader{}), &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("broken stdin: %v", err)
	}
	if _, err := runExec(execTarget{project: "nope", service: "web"}, []string{"ls"}, nil, &out, &stderr); err == nil {
		t.Error("unknown service ran")
	}
}

// A server restart mid-command leaves the command running in the pod (R9R-3):
// the error must say so, name the pod, and exit with the "unknown" code so
// an agent doesn't re-run a migration on top of the one still running.
func TestRunExecOutcomeUnknown(t *testing.T) {
	for name, end := range map[string]func(*websocket.Conn){
		"socket dropped": func(c *websocket.Conn) { _ = c.NetConn().Close() },
		"server says": func(c *websocket.Conn) {
			_ = c.WriteMessage(websocket.TextMessage, []byte(`{"error":"kuso-server restarted","mayBeRunning":true}`))
		},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := (&websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}).Upgrade(w, r, http.Header{"X-Kuso-Exec-Pod": {"web-7"}})
			if err != nil {
				return
			}
			defer c.Close()
			_, _, _ = c.ReadMessage()
			_ = c.WriteMessage(websocket.BinaryMessage, []byte("\x01start\n"))
			end(c)
		}))
		api = &kusoApi.KusoClient{}
		api.Init(srv.URL, "t")
		var out, stderr bytes.Buffer
		_, err := runExec(webTarget, []string{"sh", "-c", "sleep 40"}, nil, &out, &stderr)
		srv.Close()
		api = nil
		if err == nil || exitCodeOf(err) != execUnknownExit {
			t.Fatalf("%s: %v (exit %d)", name, err, exitCodeOf(err))
		}
		msg := err.Error()
		for _, want := range []string{"may still be running in pod web-7", "'kuso exec shop web --env staging --pod web-7 -- ps'", "'kuso service pods shop web --env staging'", "'kuso run'"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: %q lacks %q", name, msg, want)
			}
		}
		for _, hint := range []string{"exec shop web --env staging --pod web-7 -- ps", "service pods shop web --env staging"} {
			if bad := checkHint(hint); bad != "" {
				t.Errorf("printed %q: %s", hint, bad)
			}
		}
		if out.String() != "start\n" {
			t.Errorf("%s: output before the drop %q", name, out.String())
		}
	}
}

type badReader struct{}

func (badReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestPodSocketURL(t *testing.T) {
	got, err := podSocketURL("https://k.example/", "exec", execTarget{project: "a", service: "b", env: "e&x"})
	if err != nil || got != "wss://k.example/ws/projects/a/services/b/exec?env=e%26x" {
		t.Errorf("%s %v", got, err)
	}
}

func TestCpRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("no tar")
	}
	ran := fakeExec(t, nil)
	pod, here := t.TempDir(), t.TempDir()
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return "ERR " + err.Error()
		}
		return string(b)
	}
	var warn bytes.Buffer

	write(filepath.Join(here, "up", "a.txt"), "a", 0o644)
	write(filepath.Join(here, "up", "sub", "run.sh"), "b", 0o755)
	if err := os.Symlink("/etc/passwd", filepath.Join(here, "up", "link")); err != nil {
		t.Fatal(err)
	}
	if n, err := cpUpload(webTarget, filepath.Join(here, "up"), pod+"/copy", &warn); err != nil || n != 2 || !strings.Contains(warn.String(), "link") {
		t.Fatalf("upload: %d %v %q", n, err, warn.String())
	}
	if read(pod+"/copy/a.txt") != "a" || read(pod+"/copy/sub/run.sh") != "b" {
		t.Error("uploaded tree is wrong")
	}
	if _, err := os.Lstat(pod + "/copy/link"); err == nil {
		t.Error("a symlink was uploaded")
	}
	if n, err := cpUpload(webTarget, filepath.Join(here, "up", "a.txt"), pod+"/copy/sub/", &warn); err != nil || n != 1 || read(pod+"/copy/sub/a.txt") != "a" {
		t.Errorf("upload into a directory: %d %v", n, err)
	}
	// The command is what the server audits: it must name what is written,
	// not only the folder (exec-6).
	if got, want := strings.Join((*ran)[len(*ran)-1], " "), "tar xf - -C "+pod+"/copy/sub -- a.txt"; got != want {
		t.Errorf("upload ran %q, want %q", got, want)
	}
	write(filepath.Join(here, "-dash"), "d", 0o644)
	if err := os.MkdirAll(pod+"/other", 0o755); err != nil {
		t.Fatal(err)
	}
	if n, err := cpUpload(webTarget, filepath.Join(here, "-dash"), pod+"/other/", &warn); err != nil || n != 1 || read(pod+"/other/-dash") != "d" {
		t.Errorf("upload of a name starting with -: %d %v", n, err)
	}
	if _, err := cpUpload(webTarget, filepath.Join(here, "up", "a.txt"), pod+"/missing/x", &warn); err == nil || !strings.Contains(err.Error(), "exited with") {
		t.Errorf("upload into a missing directory: %v", err)
	}

	// Download, over an existing link that must not be written through.
	write(pod+"/-odd name/f", "odd", 0o600)
	victim := filepath.Join(here, "victim")
	write(victim, "keep", 0o644)
	out := filepath.Join(here, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(out, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if n, err := cpDownload(webTarget, pod+"/copy/a.txt", out, &warn); err != nil || n != 1 || read(filepath.Join(out, "a.txt")) != "a" || read(victim) != "keep" {
		t.Errorf("download over a link: %d %v, victim %q", n, err, read(victim))
	}
	if n, err := cpDownload(webTarget, pod+"/copy", filepath.Join(here, "renamed"), &warn); err != nil || n != 3 || read(filepath.Join(here, "renamed", "sub", "run.sh")) != "b" {
		t.Errorf("download tree: %d %v", n, err)
	}
	if n, err := cpDownload(webTarget, pod+"/-odd name", out+"/", &warn); err != nil || n != 1 || read(filepath.Join(out, "-odd name", "f")) != "odd" {
		t.Errorf("odd name: %d %v", n, err)
	}
	if _, err := cpDownload(webTarget, pod+"/nope", out, &warn); err == nil || !strings.Contains(err.Error(), "exited with") {
		t.Errorf("missing: %v", err)
	}
	for _, bad := range []string{"relative", "/", "/..", "", "/a\nb"} {
		if _, err := cpDownload(webTarget, bad, out, &warn); err == nil {
			t.Errorf("download %q accepted", bad)
		}
		if _, err := cpUpload(webTarget, victim, bad, &warn); err == nil {
			t.Errorf("upload to %q accepted", bad)
		}
	}
	for _, c := range *ran {
		if c[0] != "tar" {
			t.Errorf("ran %v", c)
		}
	}
}

// The archive comes from the pod; nothing in it may land outside the
// destination.
func TestCpHostileArchive(t *testing.T) {
	entry := func(h tar.Header, body string) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		h.Size = int64(len(body))
		if h.Mode == 0 {
			h.Mode = 0o4777
		}
		_ = tw.WriteHeader(&h)
		_, _ = tw.Write([]byte(body))
		_ = tw.Close()
		return b.Bytes()
	}
	for name, archive := range map[string][]byte{
		"parent":   entry(tar.Header{Typeflag: tar.TypeReg, Name: "src/../../evil"}, "x"),
		"absolute": entry(tar.Header{Typeflag: tar.TypeReg, Name: "/tmp/evil"}, "x"),
		"sibling":  entry(tar.Header{Typeflag: tar.TypeReg, Name: "other"}, "x"),
		"symlink":  entry(tar.Header{Typeflag: tar.TypeSymlink, Name: "src", Linkname: "/"}, ""),
		"hardlink": entry(tar.Header{Typeflag: tar.TypeLink, Name: "src", Linkname: "/etc/passwd"}, ""),
		"garbage":  []byte(strings.Repeat("no tar here ", 200)),
		"cut":      entry(tar.Header{Typeflag: tar.TypeReg, Name: "src"}, strings.Repeat("y", 5000))[:2000],
	} {
		fakeExec(t, func() []byte { return archive })
		parent := t.TempDir()
		dst := filepath.Join(parent, "dst")
		if _, err := cpDownload(webTarget, "/src", filepath.Join(dst, "x"), io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
		_ = filepath.WalkDir(parent, func(p string, d os.DirEntry, _ error) error {
			if d.Type()&os.ModeSymlink != 0 || p == filepath.Join(parent, "evil") {
				t.Errorf("%s: wrote %s", name, p)
			}
			return nil
		})
	}
	// A link planted in the destination doesn't lead out of it either.
	fakeExec(t, func() []byte { return entry(tar.Header{Typeflag: tar.TypeReg, Name: "bin/sub/f"}, "x") })
	dst, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dst, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dst, "bin", "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := cpDownload(webTarget, "/bin", dst, io.Discard); err == nil {
		t.Error("wrote through a planted directory link")
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); err == nil {
		t.Error("escaped the destination")
	}
}

// A failing command's output must reach a -o json caller, with its exit code.
func TestExecJSONKeepsFailingOutput(t *testing.T) {
	fakeExec(t, nil)
	t.Cleanup(func() { _ = execCmd.Flags().Set("output", "text") })
	args := []string{"exec", "shop", "web", "-o", "json", "--", "sh", "-c", "echo hi; echo warn >&2; exit 4"}
	var runErr error
	stdout, _ := grabStdout(func() error { _, runErr = runRoot(t, args...); return nil })
	cmd, _, _ := rootCmd.Find(args)
	var stderr bytes.Buffer
	if code := reportFailure(cmd, args, runErr, &stderr); code != 4 {
		t.Errorf("exit code %d, want 4", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want only the error object on stderr", stdout)
	}
	var got commandError
	if err := json.Unmarshal(stderr.Bytes(), &got); err != nil {
		t.Fatalf("stderr is not one JSON object: %v\n%s", err, stderr.String())
	}
	if got.OK || got.ExitCode != 4 || got.Message != "hi" || got.Notes != "warn" || got.Command != "kuso exec" {
		t.Errorf("got %s", stderr.String())
	}
}
