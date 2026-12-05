package tools

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTrash_ListSaysWhatIsHidden(t *testing.T) {
	sess, _ := fullSession(t, true, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Kuso-Hidden", "3")
		_, _ = io.WriteString(w, `[]`)
	})
	text, isErr, err := callText(t, sess, "trash", map[string]any{"action": "list", "project": "shop"})
	if err != nil || isErr || !strings.Contains(text, "3 more item(s)") || strings.Contains(text, "is empty") {
		t.Fatalf("trash list: %q %v %v", text, isErr, err)
	}
}
