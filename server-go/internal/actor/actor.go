// Package actor carries who is behind a request past the auth layer: a
// person, an API token, or an agent session, so audit rows and revisions
// can say which one changed something.
package actor

import (
	"context"
	"regexp"
	"strings"
)

// SessionHeader names the agent session a request belongs to:
// "<agent>:<id>" ("claude-code:7f3a9c"), or just "<agent>".
const SessionHeader = "X-Kuso-Session"

// Kinds of actor.
const (
	KindHuman = "human"
	KindToken = "token"
	KindAgent = "agent"
)

// Info is the actor of one request.
type Info struct {
	Kind    string
	TokenID string
	Agent   string
	Session string
}

type ctxKey struct{}

// With returns ctx carrying a.
func With(ctx context.Context, a Info) context.Context {
	return context.WithValue(ctx, ctxKey{}, a)
}

// From returns the actor stored by With, zero when none.
func From(ctx context.Context) Info {
	a, _ := ctx.Value(ctxKey{}).(Info)
	return a
}

var sessionRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}(:[A-Za-z0-9._-]{1,64})?$`)

// ParseSession validates a session header value and splits off the agent
// name. A value that doesn't fit is ignored rather than refused: the
// header is a label, never a credential.
func ParseSession(v string) (agent, session string, ok bool) {
	v = strings.TrimSpace(v)
	if v == "" || !sessionRE.MatchString(v) {
		return "", "", false
	}
	agent, _, _ = strings.Cut(v, ":")
	return agent, v, true
}

// Resolve builds the actor of a request from how it authenticated.
func Resolve(tokenStrategy bool, tokenID, sessionHeader string) Info {
	a := Info{Kind: KindHuman}
	if tokenStrategy {
		a.Kind, a.TokenID = KindToken, tokenID
	}
	if agent, session, ok := ParseSession(sessionHeader); ok {
		a.Kind, a.Agent, a.Session = KindAgent, agent, session
	}
	return a
}
