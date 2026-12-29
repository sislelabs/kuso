package actor

import "testing"

func TestResolve(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		token  bool
		header string
		want   Info
	}{
		{false, "", Info{Kind: KindHuman}},
		{true, "", Info{Kind: KindToken, TokenID: "t"}},
		{true, "claude-code:7f3a", Info{Kind: KindAgent, TokenID: "t", Agent: "claude-code", Session: "claude-code:7f3a"}},
		{false, "cursor", Info{Kind: KindAgent, Agent: "cursor", Session: "cursor"}},
		// A label that doesn't fit is dropped, never trusted.
		{true, "Claude Code:x", Info{Kind: KindToken, TokenID: "t"}},
		{false, "a:b:c", Info{Kind: KindHuman}},
		{false, "a:" + string(make([]byte, 70)), Info{Kind: KindHuman}},
	} {
		tokenID := ""
		if c.token {
			tokenID = "t"
		}
		if got := Resolve(c.token, tokenID, c.header); got != c.want {
			t.Errorf("Resolve(%v, %q) = %+v, want %+v", c.token, c.header, got, c.want)
		}
	}
}
