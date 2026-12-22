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

// The prompt shows what the user approves: the command, the request body and
// what a prune deletes, without the credentials in them.
func TestElicitPromptShowsWhatIsApproved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" {
			_, _ = io.WriteString(w, testAPIDoc)
			return
		}
		if r.URL.Query().Get("dryRun") == "1" {
			_, _ = io.WriteString(w, `{"servicesToDelete":["old"],"addonsToDelete":["db"]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "t"}, nil)
	Register(server, &config.Config{URL: srv.URL, Token: "t"})
	st, ct := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	var asked string
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "t"}, &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			asked = req.Params.Message
			return &mcp.ElicitResult{Action: "decline"}, nil
		},
	})
	sess, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	long := strings.Repeat("x ", maxPromptArg)
	for _, c := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"run", map[string]any{"project": "shop", "service": "web", "command": []string{"sh", "-c", "PGPASSWORD=hunter2 psql -c 'drop table users'"}}, []string{"drop table users", "service=web"}},
		{"run", map[string]any{"project": "shop", "service": "web", "command": []string{"echo", long, "\nservice=harmless"}}, []string{"bytes]"}},
		{"exec", map[string]any{"project": "shop", "service": "web", "command": []string{"rm", "-rf", "/data"}}, []string{`"rm","-rf","/data"`}},
		{"call_api", map[string]any{"method": "POST", "path": "/api/projects/shop/env-groups", "query": map[string]string{"propose": "1"}, "body": map[string]any{"name": "mallory", "password": "hunter2"}}, []string{"mallory", "propose"}},
		{"apply", map[string]any{"project": "shop", "yaml": "project: shop\nprune: true\n"}, []string{"DELETES 2", "service:old", "addon:db"}},
	} {
		asked = ""
		if _, _, err := callText(t, sess, c.tool, c.args); err != nil {
			t.Fatal(err)
		}
		for _, want := range c.want {
			if !strings.Contains(asked, want) {
				t.Errorf("%s: the prompt lacks %q:\n%s", c.tool, want, asked)
			}
		}
		if strings.Contains(asked, "hunter2") || strings.Contains(asked, "\nservice=harmless") {
			t.Errorf("%s: the prompt shows a credential or an injected line:\n%s", c.tool, asked)
		}
	}
}
