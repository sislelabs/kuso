package backup

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The server starts sending a snapshot right after it answers the request
// for it, and from another thread: its first chunk can arrive first. The
// backup then read the chunk as the answer and failed.
func TestNATSBackup_ChunkBeforeTheReply(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	frame := "\xff\x06\x00\x00sNaPpY"
	served := make(chan error, 1)
	go func() { served <- serveNATSSnapshot(ln, frame) }()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	dir := t.TempDir()
	cmd := exec.Command(python, "scripts/nats.py", "backup", dir)
	cmd.Env = append(os.Environ(), "NATS_HOST=127.0.0.1", "NATS_PORT="+port, "NATS_TOKEN=x", "PYTHONDONTWRITEBYTECODE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("backup: %v\n%s", err, out)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "0.s2")); err != nil || string(got) != frame {
		t.Errorf("snapshot = %q, %v; want %q", got, err, frame)
	}
}

// serveNATSSnapshot is a NATS server with one stream, whose snapshot chunk
// overtakes the reply.
func serveNATSSnapshot(ln net.Listener, frame string) error {
	c, err := ln.Accept()
	if err != nil {
		return err
	}
	defer c.Close()
	fmt.Fprint(c, "INFO {}\r\n")
	msg := func(subject, sid, body string) { fmt.Fprintf(c, "MSG %s %s %d\r\n%s\r\n", subject, sid, len(body), body) }
	subs := map[string]string{}
	in := bufio.NewScanner(c)
	for in.Scan() {
		f := strings.Fields(in.Text())
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "PING":
			fmt.Fprint(c, "PONG\r\n")
		case "SUB":
			subs[f[1]] = f[2]
		case "PUB":
			if len(f) < 4 {
				continue
			}
			subject, reply := f[1], f[2]
			if !in.Scan() {
				return in.Err()
			}
			switch {
			case strings.HasSuffix(subject, "STREAM.LIST"):
				msg(reply, subs[reply], `{"total":1,"streams":[{"config":{"name":"S","storage":"file"}}]}`)
			case strings.HasSuffix(subject, "STREAM.SNAPSHOT.S"):
				_, inbox, _ := strings.Cut(in.Text(), `"deliver_subject": "`)
				inbox, _, _ = strings.Cut(inbox, `"`)
				msg(inbox, subs[inbox], frame)
				msg(reply, subs[reply], `{"config":{"name":"S"},"state":{"messages":1}}`)
				msg(inbox, subs[inbox], "")
			}
		}
	}
	return in.Err()
}
