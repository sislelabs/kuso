package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Anyone who can post in the channel reaches these handlers, so only a
// listed user or role may turn a message or reaction into feedback.
func TestOnlyOperatorsReachKuso(t *testing.T) {
	const user, role, stranger = "111", "222", "333"
	message := func(id string, roles []string, text string) func(*bot) {
		return func(b *bot) {
			b.onMessageCreate(b.dg, &discordgo.MessageCreate{Message: &discordgo.Message{
				ChannelID: "th", Content: text, Author: &discordgo.User{ID: id}, Member: &discordgo.Member{Roles: roles}}})
		}
	}
	reaction := func(id string, roles []string) func(*bot) {
		return func(b *bot) {
			b.onReactionAdd(b.dg, &discordgo.MessageReactionAdd{
				MessageReaction: &discordgo.MessageReaction{ChannelID: "th", UserID: id, Emoji: discordgo.Emoji{Name: emojiGo}},
				Member:          &discordgo.Member{Roles: roles}})
		}
	}
	for _, tt := range []struct {
		name          string
		operators     string
		act           []func(*bot)
		relayed, told int
		reply         string
	}{
		{"listed user", user, []func(*bot){message(user, nil, "go"), reaction(user, nil), message(user, nil, "check the lock")}, 3, 0, ""},
		{"listed role", user + ", " + role, []func(*bot){message(stranger, []string{"9", role}, "go"), reaction(stranger, []string{role})}, 2, 0, ""},
		{"stranger decides", user, []func(*bot){message(stranger, []string{"9"}, "go"), reaction(stranger, nil)}, 0, 2, "aren't on the list"},
		{"stranger chats", user, []func(*bot){message(stranger, nil, "any news?"), message(stranger, nil, "thanks")}, 0, 1, "aren't on the list"},
		{"empty list", "", []func(*bot){message(user, nil, "go")}, 0, 1, "kuso incident-agent set-discord --operators"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			relayed := 0
			kuso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				relayed++
				_, _ = io.WriteString(w, "{}")
			}))
			defer kuso.Close()
			t.Setenv("DISCORD_BOT_TOKEN", "x")
			t.Setenv("DISCORD_CHANNEL_ID", "x")
			t.Setenv("KUSO_API_URL", kuso.URL)
			t.Setenv("KUSO_BOT_TOKEN", "x")
			t.Setenv("DISCORD_OPERATOR_IDS", tt.operators)
			cfg, err := loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			dg, _ := discordgo.New("Bot x")
			var replies []string
			dg.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var m struct{ Content string }
				_ = json.NewDecoder(r.Body).Decode(&m)
				replies = append(replies, m.Content)
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
			})}
			b := newBot(cfg, dg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			b.remember("th", "inc-1")
			for _, act := range tt.act {
				act(b)
			}
			if relayed != tt.relayed || len(replies) != tt.told {
				t.Fatalf("relayed %d, replied %q; want %d relayed, %d replies", relayed, replies, tt.relayed, tt.told)
			}
			for _, r := range replies {
				if !strings.Contains(r, tt.reply) {
					t.Errorf("reply %q does not mention %q", r, tt.reply)
				}
			}
		})
	}
}

func TestMessageToAction(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		reaction string
		want     string
	}{
		// reactions take precedence and ignore content
		{"react go", "", emojiGo, "go"},
		{"react reject", "", emojiReject, "reject"},
		{"react unrelated", "", "🎉", ""},
		{"react go ignores content", "reject", emojiGo, "go"},

		// keyword content -> go
		{"go lower", "go", "", "go"},
		{"go upper", "GO", "", "go"},
		{"go padded", "  go  ", "", "go"},
		{"approve", "approve", "", "go"},
		{"ship", "ship", "", "go"},
		{"yes", "yes", "", "go"},
		{"lgtm", "LGTM", "", "go"},

		// keyword content -> reject
		{"reject", "reject", "", "reject"},
		{"no", "no", "", "reject"},
		{"cancel", "Cancel", "", "reject"},
		{"stop", "stop", "", "reject"},
		{"abort", "abort", "", "reject"},

		// free text -> text
		{"freeform", "actually it's the migration lock", "", "text"},
		{"go in sentence is text", "go check the migration", "", "text"},
		{"reject in sentence is text", "do not reject the connection", "", "text"},

		// nothing to do
		{"empty both", "", "", ""},
		{"whitespace only", "   ", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := messageToAction(tt.content, tt.reaction); got != tt.want {
				t.Errorf("messageToAction(%q, %q) = %q, want %q", tt.content, tt.reaction, got, tt.want)
			}
		})
	}
}

func TestThreadName(t *testing.T) {
	tests := []struct {
		name string
		in   incident
		want string
	}{
		{
			name: "project and service",
			in:   incident{ID: "inc-1", Project: "shop", Service: "api", Title: "CrashLoopBackOff"},
			want: "incident: shop/api — CrashLoopBackOff",
		},
		{
			name: "no service",
			in:   incident{ID: "inc-2", Project: "shop", Title: "node down"},
			want: "incident: shop — node down",
		},
		{
			name: "falls back to id when no title",
			in:   incident{ID: "inc-3", Project: "shop"},
			want: "incident: shop — inc-3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := threadName(tt.in); got != tt.want {
				t.Errorf("threadName = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestThreadNameTruncatedTo100(t *testing.T) {
	long := ""
	for i := 0; i < 200; i++ {
		long += "x"
	}
	got := threadName(incident{ID: "inc-x", Project: "p", Title: long})
	if len([]rune(got)) > 100 {
		t.Errorf("threadName length = %d runes, want <= 100", len([]rune(got)))
	}
}

func TestSplitForDiscord(t *testing.T) {
	// short passes through unchanged
	if got := splitForDiscord("hello"); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("short split = %v, want [hello]", got)
	}

	// long is chunked, every chunk under the 2000 hard cap, and reassembles
	big := make([]byte, 5000)
	for i := range big {
		if i%80 == 0 {
			big[i] = '\n'
		} else {
			big[i] = 'a'
		}
	}
	chunks := splitForDiscord(string(big))
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	var reassembled string
	for _, c := range chunks {
		if len(c) > 2000 {
			t.Errorf("chunk len %d exceeds Discord 2000 cap", len(c))
		}
		reassembled += c
	}
	if reassembled != string(big) {
		t.Errorf("reassembled chunks != original")
	}
}

// Findings quote attacker-influenced logs: whatever mentions they hold
// must not ping anyone (hostile-4).
func TestPostsParseNoMentions(t *testing.T) {
	kuso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "{}") }))
	defer kuso.Close()
	t.Setenv("DISCORD_BOT_TOKEN", "x")
	t.Setenv("DISCORD_CHANNEL_ID", "chan")
	t.Setenv("KUSO_API_URL", kuso.URL)
	t.Setenv("KUSO_BOT_TOKEN", "x")
	t.Setenv("DISCORD_OPERATOR_IDS", "1")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	dg, _ := discordgo.New("Bot x")
	var posts []map[string]json.RawMessage
	dg.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"id":"th1"}`
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages") {
			var m map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&m)
			posts = append(posts, m)
			body = "{}"
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	b := newBot(cfg, dg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	in := incident{ID: "inc-1", Project: "shop", Service: "web", Title: "crash",
		Findings: "The log line says: @everyone <@&123456789> <@42>"}
	if err := b.openThread(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	b.refuse("th1", "7", "go")
	if len(posts) < 2 {
		t.Fatalf("got %d posts, want the findings and a refusal", len(posts))
	}
	for _, p := range posts {
		if got := string(p["allowed_mentions"]); got != `{"parse":[],"replied_user":false}` {
			t.Errorf("post %s: allowed_mentions = %s, want nothing parsed", p["content"], got)
		}
	}
}
