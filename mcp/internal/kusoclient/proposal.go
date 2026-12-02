package kusoclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// Proposal is a tool call's ask that a change production refuses becomes a
// change request for a project admin. Message is the server's answer once
// one was made.
type Proposal struct {
	Reason string

	mu      sync.Mutex
	message string
}

// Message is what the server said when it recorded a change request, or "".
func (p *Proposal) Message() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.message
}

type proposalKey struct{}

// WithProposal makes the writes of ctx ask for a change request.
func WithProposal(ctx context.Context, reason string) (context.Context, *Proposal) {
	p := &Proposal{Reason: reason}
	return context.WithValue(ctx, proposalKey{}, p), p
}

func proposalOf(ctx context.Context) *Proposal {
	p, _ := ctx.Value(proposalKey{}).(*Proposal)
	return p
}

// proposePath adds ?propose=1 to a write's path when ctx asks for it.
func proposePath(ctx context.Context, method, path string) string {
	p := proposalOf(ctx)
	if p == nil || method == http.MethodGet || method == http.MethodHead {
		return path
	}
	q := url.Values{"propose": {"1"}}
	if p.Reason != "" {
		q.Set("proposeReason", p.Reason)
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + q.Encode()
}

// recordProposal reports whether body is a recorded change request, and
// keeps its message.
func recordProposal(ctx context.Context, status int, body []byte) bool {
	p := proposalOf(ctx)
	if p == nil || status != http.StatusAccepted {
		return false
	}
	var v struct {
		ChangeRequest *struct{} `json:"changeRequest"`
		Message       string    `json:"message"`
	}
	if json.Unmarshal(body, &v) != nil || v.ChangeRequest == nil {
		return false
	}
	p.mu.Lock()
	p.message = v.Message
	p.mu.Unlock()
	return true
}
