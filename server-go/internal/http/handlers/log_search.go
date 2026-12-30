// Log search endpoint. Backed by the LogLine table populated by the
// logship goroutine. FTS5 MATCH grammar — phrase with quotes,
// AND/OR/NOT, prefix (foo*), no implicit boolean (FTS5 default is
// AND-of-tokens). The search is scoped to a single (project, service).

package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/logship"
)

type LogSearchHandler struct {
	// DB is the main kuso DB — used here only for the project-access
	// tenancy check (requireProjectAccess reads UserGroup from main).
	DB *db.DB
	// LogDB is the dedicated log-storage SQLite handle. As of
	// v0.7.17 LogLine + LogLineFts live in their own file so the
	// search read path doesn't contend with control-plane writes.
	// When nil, /logs/search returns 503 — the operator probably
	// disabled the shipper and the search index is empty anyway.
	LogDB  *db.LogDB
	Logger *slog.Logger
	// Kube + Namespace resolve the env a token limited to environments names.
	Kube      *kube.Client
	Namespace string

	retentionMu sync.Mutex
	retention   logRetention
	retentionAt time.Time
}

// logRetention tells the reader how far back the archive actually goes:
// under the byte budget that can be hours, not the configured days.
type logRetention struct {
	OldestTs       *time.Time `json:"oldestTs,omitempty"`
	ConfiguredDays int        `json:"configuredDays"`
}

const logRetentionTTL = time.Minute

func (h *LogSearchHandler) cachedRetention(ctx context.Context) logRetention {
	h.retentionMu.Lock()
	defer h.retentionMu.Unlock()
	if !h.retentionAt.IsZero() && time.Since(h.retentionAt) < logRetentionTTL {
		return h.retention
	}
	r := logRetention{ConfiguredDays: int(logship.ConfiguredRetention().Hours() / 24)}
	if oldest, err := h.LogDB.OldestLogTs(ctx); err == nil && !oldest.IsZero() {
		r.OldestTs = &oldest
	}
	h.retention, h.retentionAt = r, time.Now()
	return r
}

func (h *LogSearchHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/logs/search", h.Search)
	// Project-wide search — useful for "what crashed in this project
	// in the last hour" without paging through services.
	r.Get("/api/projects/{project}/logs/search", h.SearchProject)
}

func (h *LogSearchHandler) Search(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	h.search(w, r, project, service)
}

func (h *LogSearchHandler) SearchProject(w http.ResponseWriter, r *http.Request) {
	h.search(w, r, chi.URLParam(r, "project"), "")
}

func (h *LogSearchHandler) search(w http.ResponseWriter, r *http.Request, project, service string) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	// beforeId is the keyset cursor for scrolling back past the first
	// page. Garbage parses to 0, which just means "newest page".
	beforeID, _ := strconv.ParseInt(q.Get("beforeId"), 10, 64)
	// afterId pages forward from an anchor line (log context view).
	afterID, _ := strconv.ParseInt(q.Get("afterId"), 10, 64)
	since := parseTs(q.Get("since"))
	until := parseTs(q.Get("until"))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	service, env, ok := storedEnvFilter(ctx, w, h.Kube, h.Namespace, project, service, q.Get("env"))
	if !ok {
		return
	}
	// LogLine.service carries the FQ form (`<project>-<service>`) —
	// the log shipper reads the pod's `kuso.sislelabs.com/service`
	// label which the helm chart stamps with the FQ name. The URL
	// param is the short form. Without this prefix dance, the
	// `WHERE service = ?` matched zero rows on every search and the
	// UI showed "No log lines from this service in the last 1h"
	// even when 400k rows existed.
	if service != "" {
		service = kube.ServiceFQN(project, service)
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	// A bound that doesn't parse must not turn into "no bound".
	for key, t := range map[string]time.Time{"since": since, "until": until} {
		if q.Get(key) != "" && t.IsZero() {
			writeErr(w, http.StatusBadRequest, key+" must be a time or a lookback like 1h or 7d")
			return
		}
	}
	if h.LogDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "log search storage not configured")
		return
	}
	rows, err := h.LogDB.SearchLogs(ctx, db.SearchLogsRequest{
		Project:  project,
		Service:  service,
		Env:      env,
		Queries:  q["q"],
		Since:    since,
		Until:    until,
		Limit:    limit,
		BeforeID: beforeID,
		AfterID:  afterID,
	})
	switch {
	case errors.Is(err, db.ErrLogQueryTooShort):
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("search text needs at least %d characters", db.MinLogQueryRunes))
		return
	case errors.Is(err, db.ErrLogTooManyTerms):
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("at most %d search texts (q) per search", db.MaxLogQueryTerms))
		return
	case errors.Is(err, db.ErrLogSearchTooBroad), errors.Is(err, context.DeadlineExceeded):
		writeErr(w, http.StatusUnprocessableEntity, "search too broad: narrow the time range, pick a service, or use a longer search text")
		return
	}
	if err != nil {
		// Don't leak FTS5 grammar errors back to the caller — those are
		// implementation details of the search engine and a probe vector
		// for an attacker who wants to fingerprint the server.
		h.Logger.Error("log search", "err", err)
		writeErr(w, http.StatusInternalServerError, "search failed")
		return
	}
	// Archived lines outlive their service, so only an empty first page for
	// a name that doesn't exist is a 404 (a typo, not "no lines").
	if len(rows) == 0 && beforeID <= 0 && afterID <= 0 && !requireParent(ctx, w, h.Kube, h.Namespace, project, service) {
		return
	}
	// nextBeforeId is the cursor for the following (older) page. A short
	// page means we hit the end of the archive, so the cursor is omitted
	// and the client stops asking. Rows are newest-first, so the oldest
	// id is the last element.
	resp := map[string]any{
		"project": project,
		"service": service,
		"q":       q.Get("q"),
		// terms tells a client this server ORs every q, not just the first.
		"terms": q["q"],
		"lines": rows,
	}
	if beforeID <= 0 && afterID <= 0 {
		resp["retention"] = h.cachedRetention(ctx)
	}
	if afterID > 0 && beforeID <= 0 {
		// Echoed so a client can tell this server honoured the forward
		// cursor (older servers ignore the param and return newest-first).
		resp["afterId"] = afterID
	} else if len(rows) > 0 && len(rows) == db.ClampLogLimit(limit) {
		resp["nextBeforeId"] = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// parseTs accepts RFC3339, "1700000000" (unix), or a lookback relative
// to now ("1h", "7d"). A relative value used to parse as zero, which
// meant an unbounded scan of the whole archive. Returns zero on
// empty/garbage.
func parseTs(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0)
	}
	if d, err := parseRangeDuration(s); err == nil {
		return time.Now().Add(-d)
	}
	return time.Time{}
}
