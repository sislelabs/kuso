package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// Session is one agent session's summary, from the audit rows it wrote.
type Session struct {
	Session  string    `json:"session"`
	Agent    string    `json:"agent"`
	User     string    `json:"user"`
	TokenID  string    `json:"tokenId,omitempty"`
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Changes  int       `json:"changes"`
	Projects []string  `json:"projects"`
}

// ListSessions returns the newest sessions, at most limit. user limits
// them to one user's ("" = everyone's); tokenID to the rows that token
// wrote, so a session it shares with its person counts only its own.
func (s *Service) ListSessions(ctx context.Context, user, tokenID string, limit int) ([]Session, error) {
	if s == nil || !s.Enabled || s.DB == nil {
		return []Session{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT "session", min("agent"), min("user"), max("tokenId"), min(timestamp), max(timestamp), count(*),
       array_remove(array_agg(DISTINCT pipeline), '')
FROM "Audit"
WHERE "session" <> '' AND ($1 = '' OR "user" = $1) AND ($3 = '' OR "tokenId" = $3)
GROUP BY "session"
ORDER BY max(timestamp) DESC
LIMIT $2`, user, limit, tokenID)
	if err != nil {
		return nil, fmt.Errorf("audit: list sessions: %w", err)
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var x Session
		if err := rows.Scan(&x.Session, &x.Agent, &x.User, &x.TokenID, &x.First, &x.Last, &x.Changes, pq.Array(&x.Projects)); err != nil {
			return nil, fmt.Errorf("audit: scan session: %w", err)
		}
		if x.Projects == nil {
			x.Projects = []string{}
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// GetForSession returns one session's rows, oldest first.
func (s *Service) GetForSession(ctx context.Context, session string) ([]Entry, error) {
	if s == nil || !s.Enabled || s.DB == nil || session == "" {
		return []Entry{}, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT `+entryCols+`
FROM "Audit" WHERE "session" = $1
ORDER BY id ASC
LIMIT 1000`, session)
	if err != nil {
		return nil, fmt.Errorf("audit: get session: %w", err)
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := scanEntry(rows, &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
