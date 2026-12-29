package github

import (
	"strings"
	"testing"
)

func TestDetectFromFiles_DotNet(t *testing.T) {
	t.Parallel()
	noRead := func(string) string { return "" }
	cases := []struct {
		name        string
		files       []string
		wantRuntime string
		wantPort    int
	}{
		{"csproj at root", []string{"Program.cs", "MyApp.csproj"}, "dockerfile", 8080},
		// MVC templates often ship a package.json for front-end tooling.
		{"csproj with package.json", []string{"package.json", "Web.csproj"}, "dockerfile", 8080},
		{"Dockerfile wins over csproj", []string{"Dockerfile", "MyApp.csproj"}, "dockerfile", 8080},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectFromFiles(tc.files, noRead)
			if got.Runtime != tc.wantRuntime || got.Port != tc.wantPort {
				t.Fatalf("got runtime=%s port=%d (%s), want runtime=%s port=%d",
					got.Runtime, got.Port, got.Reason, tc.wantRuntime, tc.wantPort)
			}
		})
	}
}

// A solution layout can't build from the repo root; the reason has to
// tell the caller which --path to use instead.
func TestDetectFromFiles_DotNetInSubdirPointsAtPath(t *testing.T) {
	t.Parallel()
	got := DetectFromFiles([]string{"MyApp.sln", "MyApp/MyApp.csproj", "MyApp/Program.cs"}, func(string) string { return "" })
	if got.Runtime != "nixpacks" || !strings.Contains(got.Reason, "--path MyApp") {
		t.Fatalf("got runtime=%s reason=%q, want nixpacks fallback with a --path MyApp hint", got.Runtime, got.Reason)
	}
}

func TestGuessNodePort(t *testing.T) {
	t.Parallel()
	for start, want := range map[string]int{
		"next start -p 3001":                                     3001,
		"next start --port=4000 -H 0.0.0.0":                      4000,
		"cross-env NODE_ENV=production PORT=5000 node server.js": 5000,
		"next start -p ${PORT:-3001}":                            3000,
		"next start":                                             3000,
		"next start -p 99999":                                    3000,
		"":                                                       3000,
	} {
		if got := guessNodePort(`{"scripts":{"dev":"next dev -p 9","start":"` + start + `"}}`); got != want {
			t.Errorf("%q: port %d, want %d", start, got, want)
		}
	}
}
