package tools

import (
	"net/http"
	"strings"
	"testing"
)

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
