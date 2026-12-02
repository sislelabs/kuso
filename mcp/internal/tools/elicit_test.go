package tools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// A client that supports elicitation is asked to approve a write; its
// answer decides, and a stateless server never asks.
func TestElicitConfirm(t *testing.T) {
	for name, c := range map[string]struct {
		answer    string
		stateless bool
		sent      bool
		want      string
	}{
		"accepted":  {"accept", false, true, "restart"},
		"declined":  {"decline", false, false, "did not approve"},
		"stateless": {"accept", true, false, "confirm=true is required"},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var posts int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					mu.Lock()
					posts++
					mu.Unlock()
				}
				_, _ = io.WriteString(w, `{}`)
			}))
			t.Cleanup(srv.Close)
			server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "t"}, nil)
			Register(server, &config.Config{URL: srv.URL, Token: "t", Stateless: c.stateless})
			st, ct := mcp.NewInMemoryTransports()
			if _, err := server.Connect(context.Background(), st, nil); err != nil {
				t.Fatal(err)
			}
			var asked string
			client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "t"}, &mcp.ClientOptions{
				ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked = req.Params.Message
					return &mcp.ElicitResult{Action: c.answer}, nil
				},
			})
			sess, err := client.Connect(context.Background(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sess.Close() })
			text, isErr, err := callText(t, sess, "manage_service", map[string]any{"project": "shop", "service": "api", "action": "restart", "env": "staging"})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, c.want) || isErr == c.sent {
				t.Errorf("isErr=%v text=%s", isErr, text)
			}
			if (posts > 0) != c.sent {
				t.Errorf("%d writes sent", posts)
			}
			if !c.stateless && !strings.Contains(asked, "manage_service") {
				t.Errorf("the user was asked %q", asked)
			}
		})
	}
}
