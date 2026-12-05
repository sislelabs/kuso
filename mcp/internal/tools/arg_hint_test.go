package tools

import (
	"net/http"
	"strings"
	"testing"
)

// Right after add the server has no CronJob yet and answers 409; run waits
// that out instead of failing.
func TestManageCronRunWaitsForSetUp(t *testing.T) {
	fastWait(t)
	n := 0
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"crons: conflict: the cron has not been set up on the cluster yet; try again in a minute"}`))
			return
		}
		_, _ = w.Write([]byte(`{"name":"j1"}`))
	})
	text, isErr, err := callText(t, sess, "manage_cron", map[string]any{"project": "p", "service": "web", "name": "x", "action": "run", "confirm": true})
	if err != nil || isErr || !strings.Contains(text, "run j1 started") || n != 2 {
		t.Fatalf("%q %v %v after %d calls", text, isErr, err, n)
	}
}

// In run, env is extra variables and environment names the environment;
// every other tool uses env for the environment, so env:"staging" is the
// natural mistake and the type error alone didn't say what to send.
func TestRunEnvStringPointsAtEnvironment(t *testing.T) {
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	text, isErr, err := callText(t, sess, "run", map[string]any{"project": "p", "service": "web", "command": []string{"x"}, "env": "staging", "confirm": true})
	if err != nil || !isErr || !strings.Contains(text, `environment="staging"`) {
		t.Fatalf("%q %v %v", text, isErr, err)
	}
}

// A wrong argument name ("sql" for "query", "subscribe" for "addons") was
// refused naming only the bad key; the agent then guessed. The refusal now
// names the key the tool takes.
func TestUnknownArgumentNamesTheRightKey(t *testing.T) {
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"sql_query", map[string]any{"project": "p", "addon": "db", "sql": "SELECT 1"}, "query"},
		{"sql_query", map[string]any{"project": "p", "addon": "db", "querry": "SELECT 1"}, `Did you mean "query" for "querry"?`},
		{"subscribe_addon", map[string]any{"project": "p", "service": "web", "addons": []string{"db"}, "confirm": true}, "subscribe"},
	} {
		text, isErr, err := callText(t, sess, c.tool, c.args)
		msg := text
		if err != nil {
			msg = err.Error()
		}
		if (err == nil && !isErr) || !strings.Contains(msg, c.tool+" takes: ") || !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q (err=%v)", c.tool, msg, err)
		}
	}
}
