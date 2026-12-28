package kusoCli

import (
	"strings"
	"testing"
)

func TestPickShellPodPrefersTheCurrentReplicaSet(t *testing.T) {
	pods := []kubectlShellPod{{Name: "old", Ready: true}, {Name: "new", Ready: true, Current: true}}
	if got := pickShellPod(pods, ""); got != "new" {
		t.Errorf("got %s, want new", got)
	}
	if got := pickShellPod(pods, "old"); got != "old" {
		t.Errorf("got %s, want the named pod", got)
	}
	if got := pickShellPod(pods, "gone"); got != "" {
		t.Errorf("got %s for a pod that is gone, want none", got)
	}
	if got := pickShellPod(pods[:1], ""); got != "old" {
		t.Errorf("got %s, want old", got)
	}
}

func TestShellTerminalURL(t *testing.T) {
	got, err := shellTerminalURL("https://kuso.example.com/", "shop", "api", "staging", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	want := "wss://kuso.example.com/ws/projects/shop/services/api/terminal?container=web&env=staging"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// --kubectl used to exec against whatever kubeconfig context was
// current, which could be a different cluster.
func TestShellKubectlRequiresContext(t *testing.T) {
	shellContext = ""
	err := runKubectlShell("shop", "api")
	if err == nil || !strings.Contains(err.Error(), "--context") {
		t.Fatalf("want --context requirement, got %v", err)
	}
}

func TestShellEndErrorCarriesTheRemoteExitCode(t *testing.T) {
	cases := map[string]string{
		"\r\n[kuso] session ended: command terminated with exit code 3\r\n":     "command exited with 3",
		"\r\n[kuso] session ended: command terminated with exit code 137\r\n":   "command exited with 137",
		"\r\n[kuso] session ended: exec: \"sh\": executable file not found\r\n": `exec: "sh": executable file not found`,
		"\r\n[kuso] exec setup failed: boom\r\n":                                "boom",
	}
	for frame, want := range cases {
		err := shellEndError(frame)
		if err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %q", frame, err, want)
		}
	}
	if err := shellEndError("$ echo [kuso] session ended: x\r\n"); err != nil {
		t.Errorf("ordinary output read as an ending: %v", err)
	}
}
