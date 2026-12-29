package nodejoin

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"kuso/server/internal/testsh"
)

var testRegistry = Registry{Host: "kuso-registry.kuso.svc.cluster.local:5000", IP: "10.43.9.9", Username: "kuso", Password: "abc123"}

// prepRoot is a scratch /etc; stub commands shadow the host's.
func prepRoot(t *testing.T) (etc, path string) {
	t.Helper()
	root := t.TempDir()
	etc, bin := filepath.Join(root, "etc"), filepath.Join(root, "bin")
	for _, d := range []string{filepath.Join(etc, "rancher/k3s"), bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(etc, "hosts"), "127.0.0.1 localhost\n", 0o644)
	for name, body := range map[string]string{
		"sysctl": "exit 0", "systemctl": "exit 3", "sudo": `[ "$1" = -n ] && shift; exec "$@"`,
	} {
		testsh.Stub(t, filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		testsh.Stub(t, filepath.Join(bin, "sha256sum"), "#!/bin/sh\nexec shasum -a 256 \"$@\"\n")
	}
	return etc, bin + ":" + os.Getenv("PATH")
}

func write(t *testing.T, file, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(file, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runPrep(t *testing.T, shell []string, etc, path string, r Registry) (string, error) {
	t.Helper()
	cmd := exec.Command(shell[0], shell[1:]...)
	cmd.Stdin = strings.NewReader(strings.ReplaceAll(buildPrepScript(r), "/etc/", etc+"/"))
	cmd.Env = []string{"PATH=" + path}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Joining nodes run this under whatever /bin/sh is.
func TestNodePrepMergesIntoExistingFiles(t *testing.T) {
	t.Parallel()
	ran := 0
	for _, shell := range [][]string{{"sh", "-s"}, {"dash", "-s"}, {"bash", "-s"}, {"busybox", "ash", "-s"}} {
		if _, err := exec.LookPath(shell[0]); err != nil {
			continue
		}
		ran++
		t.Run(shell[0], func(t *testing.T) {
			etc, path := prepRoot(t)
			hosts, reg := filepath.Join(etc, "hosts"), filepath.Join(etc, "rancher/k3s/registries.yaml")
			write(t, hosts, "127.0.0.1 localhost\n10.43.1.1 kuso-registry.kuso.svc.cluster.local mirror # old cluster\n::1 ip6-localhost\n", 0o644)
			write(t, reg, "# our mirrors\nmirrors:\n  docker.io:\n    endpoint:\n      - \"https://mirror.example\"\nconfigs:\n  acme.example:\n    auth:\n      password: acme\n", 0o644)
			for range 2 {
				out, err := runPrep(t, shell, etc, path, testRegistry)
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				if strings.Contains(out, testRegistry.Password) {
					t.Errorf("output shows the credential:\n%s", out)
				}
			}
			if got, want := read(t, hosts), "127.0.0.1 localhost\n10.43.1.1 mirror\n10.43.9.9 kuso-registry.kuso.svc.cluster.local\n::1 ip6-localhost\n"; got != want {
				t.Errorf("hosts =\n%s\nwant\n%s", got, want)
			}
			got := read(t, reg)
			for _, want := range []string{"# our mirrors", "https://mirror.example", "password: acme", "http://" + testRegistry.Host, `password: "abc123"`, "# kuso-registry-auth: "} {
				if strings.Count(got, want) != 1 {
					t.Errorf("want %q once in:\n%s", want, got)
				}
			}
			if fi, _ := os.Stat(reg); fi.Mode().Perm() != 0o600 {
				t.Errorf("registries.yaml with a credential is %v", fi.Mode())
			}
			if baks, _ := filepath.Glob(reg + ".bak.*"); len(baks) != 1 {
				t.Errorf("backups: %v, want one from the only change", baks)
			}
			if !strings.Contains(read(t, filepath.Join(etc, "sysctl.d/99-kuso-inotify.conf")), "max_user_instances = 8192") {
				t.Error("inotify limits not written")
			}
		})
	}
	if ran == 0 {
		t.Skip("no shell")
	}
}

func TestNodePrepLeavesUnsupportedLayoutAlone(t *testing.T) {
	t.Parallel()
	etc, path := prepRoot(t)
	reg := filepath.Join(etc, "rancher/k3s/registries.yaml")
	const inline = "mirrors: {docker.io: {endpoint: [x]}}\n"
	write(t, reg, inline, 0o600)
	out, err := runPrep(t, []string{"sh", "-s"}, etc, path, testRegistry)
	if err == nil || !strings.Contains(out, "block style") || read(t, reg) != inline {
		t.Errorf("err=%v\n%s\n%s", err, out, read(t, reg))
	}
}

// An SSH-joined node must get the registry wiring before k3s starts, with the
// credential on stdin: a command line shows in the host's process list.
func TestSSHJoinPreparesNodeBeforeInstall(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var cmds, stdins []string
	cli := sshPipe(t, func(cmd, stdin string) string {
		mu.Lock()
		defer mu.Unlock()
		cmds, stdins = append(cmds, cmd), append(stdins, stdin)
		switch {
		case strings.Contains(cmd, "/dev/tcp"):
			return "OK\n"
		case cmd == prepCommand:
			return "[kuso] wiring\n"
		}
		return "n1\n"
	})
	res, err := joinOver(context.Background(), cli, JoinSpec{K3sURL: "https://1.2.3.4:6443", K3sToken: "tok", Registry: testRegistry})
	if err != nil {
		t.Fatal(err)
	}
	if len(cmds) != 4 || cmds[1] != prepCommand || !strings.Contains(cmds[2], "K3S_TOKEN=") {
		t.Fatalf("commands: %q", cmds)
	}
	if strings.Contains(strings.Join(cmds, "\n"), testRegistry.Password) || strings.Contains(res.Output, testRegistry.Password) {
		t.Error("credential on a command line or in the output")
	}
	if stdins[1] != buildPrepScript(testRegistry) {
		t.Error("preparation script not sent on stdin")
	}
	if !strings.Contains(res.Output, "wiring") {
		t.Errorf("output lost the preparation log: %q", res.Output)
	}
}

func sshPipe(t *testing.T, handle func(cmd, stdin string) string) *ssh.Client {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		cfg := &ssh.ServerConfig{NoClientAuth: true}
		cfg.AddHostKey(signer)
		_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nc := range chans {
			ch, chReqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				for req := range chReqs {
					var p struct{ Command string }
					_ = ssh.Unmarshal(req.Payload, &p)
					_ = req.Reply(req.Type == "exec", nil)
					if req.Type != "exec" {
						continue
					}
					in, _ := io.ReadAll(ch)
					_, _ = io.WriteString(ch, handle(p.Command, string(in)))
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					_ = ch.Close()
				}
			}()
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, "test", &ssh.ClientConfig{HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	cli := ssh.NewClient(c, chans, reqs)
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// `curl -f -w ... || echo 000` glued the fallback to the code curl had already
// printed, so an expired token read as 410000 and an unreachable server as
// 000000, which was never retried.
func TestBootstrapScriptReadsRegisterStatus(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	for _, c := range []struct {
		status, exit, attempts int
		want                   string
	}{
		{http.StatusGone, 2, 1, "already used, expired, or revoked"},
		{http.StatusNotFound, 2, 1, "not recognized"},
		{http.StatusBadRequest, 3, 1, "http=400"},
		{http.StatusServiceUnavailable, 4, 4, "after 4 attempts (last http=503)"},
		{0, 4, 4, "after 4 attempts (last http=000)"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c.status) }))
		if c.status == 0 {
			srv.Close()
		} else {
			defer srv.Close()
		}
		s, err := RenderScript(ScriptParams{PublicURL: srv.URL, JTI: "j"})
		if err != nil {
			t.Fatal(err)
		}
		// Skip the waits and the cloud metadata probes.
		s = strings.ReplaceAll(s, "http://169.254.169.254", "http://127.0.0.1:1")
		out, err := exec.Command("sh", "-c", "sleep() { :; }\n"+s).CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		if n := strings.Count(string(out), "registering with kuso"); code != c.exit || n != c.attempts || !strings.Contains(string(out), c.want) {
			t.Errorf("status %d: exit %d after %d attempts, want %d after %d:\n%s", c.status, code, n, c.exit, c.attempts, out)
		}
	}
}
