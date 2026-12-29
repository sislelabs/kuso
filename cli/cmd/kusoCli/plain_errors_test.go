package kusoCli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestPlainError(t *testing.T) {
	for _, tc := range []struct {
		msg, project, service string
		want                  []string
	}{
		{`shop/web (production) is not serving: container "app" in CrashLoopBackOff`, "shop", "web",
			[]string{"the app keeps crashing on start (", "CrashLoopBackOff)", "next: kuso service crash shop web"}},
		{`Back-off pulling image: ImagePullBackOff`, "shop", "web --env staging",
			[]string{"can't download the app's image", "next: kuso build list shop web --env staging"}},
		{`Can't start: The image is built for amd64, and this cluster only has arm64 nodes (reason unschedulable; Unschedulable: 0/2 nodes are available: 1 Insufficient cpu)`, "shop", "web",
			[]string{"the CPU type the image was built for", "next: kuso node list"}},
		{`0/3 nodes are available: 3 Insufficient memory`, "", "", []string{"no server has room", "next: kuso node list"}},
		{`Operation cannot be fulfilled on kusoservices "shop-web": the object has been modified; please apply your changes to the latest version and try again (409)`, "", "",
			[]string{"run the command again"}},
		{`Get "https://k/api": context deadline exceeded`, "", "", []string{"didn't answer in time", "next: kuso doctor"}},
		// A blackholed address printed only the raw dial error.
		{`Get "https://kuso.example.com/api/projects": dial tcp 10.255.255.1:443: i/o timeout (Client.Timeout exceeded while awaiting headers)`, "", "",
			[]string{"can't reach kuso at https://kuso.example.com (", "next: kuso doctor"}},
		{`Get "https://kuso.example.com/api/projects": dial tcp 127.0.0.1:443: connect: connection refused`, "", "",
			[]string{"can't reach kuso at https://kuso.example.com"}},
		// No service named: no command that needs one.
		{`OOMKilled`, "shop", "", []string{"ran out of memory"}},
	} {
		got := plainError(errors.New(tc.msg), tc.project, tc.service)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q: %q lacks %q", tc.msg, got, w)
			}
		}
		if tc.service == "" && strings.Contains(got, "kuso service") {
			t.Errorf("%q: %q names a service command with no service", tc.msg, got)
		}
	}
	if got := plainError(errors.New("project shop not found (404)"), "shop", ""); got != "project shop not found (404)" {
		t.Errorf("a plain message changed: %q", got)
	}
}

func TestPlainErrorLeavesWhatKusoAnsweredWith(t *testing.T) {
	msg := `list pods: Get "https://10.43.0.1:443/api/v1/pods": dial tcp 10.43.0.1:443: connect: connection refused`
	err := fmt.Errorf("tables: %w", newAPIError(502, `{"error":`+strconv.Quote(msg)+`}`))
	if got := plainError(err, "shop", ""); got != err.Error() {
		t.Errorf("kuso answered, but the message says it can't be reached: %q", got)
	}
}

func TestFailedTargetNamesTheEnvironment(t *testing.T) {
	enforceArgContracts(rootCmd)
	f := &copyProject{project: "shop", service: "web"}
	f.serve(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"service", "crash", "shop", "web"}, "web"},
		{[]string{"service", "crash", "shop", "web", "--env", "staging"}, "web --env staging"},
		{[]string{"build", "list", "shop", "web-staging"}, "web --env staging"},
	} {
		captureStdout(t, func() { _, _ = runRoot(t, tc.args...) })
		cmd, _, err := rootCmd.Find(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		if p, s := failedTarget(cmd); p != "shop" || s != tc.want {
			t.Errorf("%v: %q %q, want shop %q", tc.args, p, s, tc.want)
		}
	}
}
