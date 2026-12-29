package projects

import (
	"strings"
	"testing"

	"kuso/server/internal/podreason"
)

func TestListeningPort(t *testing.T) {
	t.Parallel()
	for log, want := range map[string]int32{
		"2026/11/30 10:00:00 Starting up on port 80":                            80,
		"Listening on http://0.0.0.0:3000":                                      3000,
		" - Local: http://localhost:3000\n ready - started server on [::]:3001": 3001,
		"Tomcat started on port(s): 8081 (http)":                                8081,
		"INFO:     Uvicorn running on http://127.0.0.1:8000":                    8000,
		"connected to postgres://db:5432/x":                                     0,
		"starting worker\n10:00:15 hello":                                       0,
		"":                                                                      0,
	} {
		if got := listeningPort(log); got != want {
			t.Errorf("%q = %d, want %d", log, got, want)
		}
	}
}

func TestDeriveEnvState_NotListening(t *testing.T) {
	t.Parallel()
	w := &podreason.PortWait{Port: 8080}
	state, detail := deriveEnvState(envStateInput{HasImage: true, HasReplicaInfo: true, Desired: 1, PortHint: w.Summary(80)})
	if state != stateDeploying || !strings.Contains(detail, "port 8080") || !strings.Contains(detail, "listens on 80") {
		t.Errorf("%s %q", state, detail)
	}
	state, detail = deriveEnvState(envStateInput{HasImage: true, HasReplicaInfo: true, Desired: 1,
		Stuck: &podreason.Issue{Kind: podreason.KindNotListening, Summary: w.Summary(80)}, PortHint: w.Summary(80)})
	if state != stateStuck || !strings.Contains(detail, "listens on 80") {
		t.Errorf("%s %q", state, detail)
	}
}
