package kube

import (
	"bufio"
	"io"
	"kuso/server/internal/testsh"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The redis snapshot client must keep a whole transfer byte for byte and fail
// on anything less: what it writes is stored as a good backup.
func TestRedisSnapshotClient(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	src, err := os.ReadFile("../../../operator/helm-charts/kusoaddon/files/rdb-fetch.py")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "'") {
		t.Error("the CronJob passes the client inside single quotes, so it can't hold one")
	}
	mark := strings.Repeat("0123456789", 4)
	rdb := "VALKEY081" + strings.Repeat("\x00\r\n0123", 40000)
	for _, tc := range []struct {
		name, server string
		reply        []string
		want, fail   string
	}{
		{"until the end marker", "valkey_version:9.2.2", []string{"\n\n$EOF:" + mark + "\r\n" + rdb + mark[:17], mark[17:]}, rdb, ""},
		{"of a known size", "redis_version:6.2.0", []string{"$280009\r\n" + rdb, "*1\r\n$4\r\nPING\r\n"}, rdb, ""},
		{"cut before the end marker", "valkey_version:9.2.2", []string{"$EOF:" + mark + "\r\n" + rdb + mark[:39]}, "", "broke off"},
		{"cut before its size", "redis_version:6.2.0", []string{"$280010\r\n" + rdb}, "", "broke off"},
		{"refused", "redis_version:6.2.0", []string{"-NOMASTERLINK no\r\n"}, "", "NOMASTERLINK"},
		{"not an RDB", "redis_version:6.2.0", []string{"$7\r\ngarbage"}, "", "not a snapshot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			got := make(chan string, 1)
			go func() {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				defer c.Close()
				var asked strings.Builder
				r := bufio.NewReader(io.TeeReader(c, &asked))
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						break
					}
					switch strings.TrimSpace(l) {
					case "AUTH", "REPLCONF":
						_, _ = io.WriteString(c, "+OK\r\n")
					case "INFO":
						info := "# Server\r\n" + tc.server + "\r\n"
						_, _ = io.WriteString(c, "$"+strconv.Itoa(len(info))+"\r\n"+info+"\r\n")
					case "SYNC":
						for _, part := range tc.reply {
							_, _ = io.WriteString(c, part)
							time.Sleep(50 * time.Millisecond)
						}
						got <- asked.String()
						return
					}
				}
			}()
			_, port, _ := net.SplitHostPort(ln.Addr().String())
			out := filepath.Join(t.TempDir(), "dump.rdb")
			cmd := exec.Command(python, "-c", strings.Replace(string(src), "6379", port, 1), out)
			cmd.Env = append(os.Environ(), "REDIS_HOST=127.0.0.1", "REDIS_PASSWORD=pw")
			log, err := cmd.CombinedOutput()
			if tc.fail != "" {
				if err == nil || !strings.Contains(string(log), tc.fail) {
					t.Fatalf("err = %v, want a failure naming %q:\n%s", err, tc.fail, log)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			if raw, _ := os.ReadFile(out); string(raw) != tc.want {
				t.Errorf("stored %d bytes, want the %d sent", len(raw), len(tc.want))
			}
			if asked := <-got; strings.Contains(asked, "9.2.2") != strings.HasPrefix(tc.server, "valkey") {
				t.Errorf("only valkey is told its own version; %s was sent %q", tc.server, asked)
			}
		})
	}
}
