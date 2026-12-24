package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/actor"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

// SessionsHandler lists agent sessions (the audit rows and revisions one
// X-Kuso-Session recorded) and undoes one as a unit, newest change first,
// through the revision undo each change already has.
type SessionsHandler struct {
	Audit  *audit.Service
	DB     *db.DB
	Logger *slog.Logger
	// API is the whole router: each undo step is the ordinary revert
	// request, so it passes the same scope, production and project gates.
	API http.Handler
	// Kube names env steps as `kuso status` does. Optional.
	Kube      *kube.Client
	Namespace string
	// Vars names what each variable step would do to each key. Optional.
	Vars VarUndoPlanner
}

// VarUndoPlanner works out a variable undo without applying it.
type VarUndoPlanner interface {
	PlanVarUndo(ctx context.Context, project, service, env string, revs []projects.VarRevision) (*projects.VarUndo, error)
	VarUndoChanges(ctx context.Context, u *projects.VarUndo) ([]projects.VarUndoChange, error)
}

// Mount registers the routes onto the bearer-protected router.
func (h *SessionsHandler) Mount(r chi.Router) {
	r.Get("/api/sessions", h.List)
	r.Get("/api/sessions/{session}", h.Show)
	r.Post("/api/sessions/{session}/undo", h.Undo)
}

// List returns the newest sessions: everyone's for an instance admin
// (?mine=1 narrows to the caller's), the caller's own for anyone else, and
// for an API token the sessions it recorded changes in, counting only its
// own.
func (h *SessionsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	user, token := claims.UserID, ""
	switch {
	case claims.Strategy == "token":
		user, token = "", claims.ID
	case isInstanceAdmin(ctx) && r.URL.Query().Get("mine") != "1":
		user = ""
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := h.Audit.ListSessions(ctx, user, token, limit)
	if err != nil {
		h.Logger.Error("list sessions", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.resolveUsers(ctx, out)
	writeJSON(w, http.StatusOK, out)
}

// sessionView is GET /api/sessions/{session}.
type sessionView struct {
	Session string        `json:"session"`
	Agent   string        `json:"agent"`
	Changes []audit.Entry `json:"changes"`
	Undo    *undoReport   `json:"undo"`
}

// Show returns a session's changes, oldest first, with the undo plan.
func (h *SessionsHandler) Show(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	session := chi.URLParam(r, "session")
	rows, others, ok := h.sessionRows(ctx, w, r, session)
	if !ok {
		return
	}
	rep := h.run(ctx, r, session, rows, others, true)
	agent, _, _ := actor.ParseSession(session)
	writeJSON(w, http.StatusOK, sessionView{Session: session, Agent: agent, Changes: rows, Undo: rep})
}

// Undo takes back every change of the session that can be undone, newest
// first. ?dryRun=true only plans. It stops at the first step that fails.
func (h *SessionsHandler) Undo(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	dryRun, ok := queryDryRun(w, r)
	if !ok {
		return
	}
	session := chi.URLParam(r, "session")
	rows, others, ok := h.sessionRows(ctx, w, r, session)
	if !ok {
		return
	}
	rep := h.run(ctx, r, session, rows, others, dryRun)
	if !dryRun && h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "warn", Action: "session.undo", Resource: "session/" + session,
			Message: "undid " + strconv.Itoa(rep.Undone) + " change(s) of agent session " + session + ", " + strconv.Itoa(len(rep.NotUndone)) + " left as they are",
		})
	}
	writeJSON(w, http.StatusOK, rep)
}

// anyonesSession: an instance admin asked for a session's changes by
// everyone (?anyone=1). Without it an admin sees and undoes only their own,
// so an undo can't take back a teammate's changes made under the same label.
func anyonesSession(ctx context.Context, r *http.Request) bool {
	c, ok := auth.ClaimsFromContext(ctx)
	return ok && c.Strategy != "token" && isInstanceAdmin(ctx) && r.URL.Query().Get("anyone") == "1"
}

// sessionRows loads a session the caller may see: their own changes in it,
// everyone's for an instance admin with ?anyone=1, and for an API token
// the changes it made itself. others is set for a token when someone else
// changed something under the same session: the person's own token.create
// from 'kuso setup agent' doesn't count, a config change does.
func (h *SessionsHandler) sessionRows(ctx context.Context, w http.ResponseWriter, r *http.Request, session string) (rows []audit.Entry, others, ok bool) {
	if _, _, ok := actor.ParseSession(session); !ok {
		writeErr(w, http.StatusBadRequest, "not a session id: it looks like <agent>:<id>, from 'kuso session list'")
		return nil, false, false
	}
	rows, err := h.Audit.GetForSession(ctx, session)
	if err != nil {
		h.Logger.Error("get session", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return nil, false, false
	}
	me := auditUser(ctx)
	if c, ok := auth.ClaimsFromContext(ctx); ok && c.Strategy == "token" {
		others = slices.ContainsFunc(rows, func(e audit.Entry) bool {
			return e.TokenID != c.ID && !strings.HasPrefix(strings.ToLower(e.Action), "token.") && !readOnlyAction(e.Action)
		})
		rows = slices.DeleteFunc(rows, func(e audit.Entry) bool { return e.TokenID != c.ID })
	} else if !anyonesSession(ctx, r) {
		rows = slices.DeleteFunc(rows, func(e audit.Entry) bool { return e.User != me })
	}
	if len(rows) == 0 {
		writeErr(w, http.StatusNotFound, "no session "+session+" (or none of yours)")
		return nil, false, false
	}
	return rows, others, true
}

// undoReport is the answer of an undo, planned or done.
type undoReport struct {
	Session string     `json:"session"`
	DryRun  bool       `json:"dryRun"`
	Steps   []undoStep `json:"steps"`
	// NotUndone are the session's changes undo leaves as they are.
	NotUndone []undoSkip `json:"notUndone"`
	Undone    int        `json:"undone"`
	// Stopped is set when a step failed; the steps after it didn't run.
	Stopped bool `json:"stopped,omitempty"`
}

// undoStep is one revision taken back.
type undoStep struct {
	Revision string `json:"revision"`
	Project  string `json:"project"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	// Shown is an environment step's "<service>/<env>": an env group's
	// copy "web-staging-production" is web/staging.
	Shown   string    `json:"shown,omitempty"`
	Summary string    `json:"summary"`
	At      time.Time `json:"at"`
	// Covers counts the session's changes this one step takes back: a
	// variable undo restores the state from before the first of them.
	Covers int    `json:"covers"`
	Status string `json:"status"` // planned, undone, refused, failed, skipped
	Reason string `json:"reason,omitempty"`
	// Changes is what a variable step does to each key, worked out before
	// it runs: "remove" for one the session added (a generated secret
	// too), "change" for one put back to its earlier value, "add" for one
	// the session removed.
	Changes []projects.VarUndoChange `json:"changes,omitempty"`
	vars    bool
}

// undoSkip is a change undo can't take back, and why.
type undoSkip struct {
	At      time.Time `json:"at"`
	Action  string    `json:"action"`
	Project string    `json:"project,omitempty"`
	Service string    `json:"service,omitempty"`
	Message string    `json:"message"`
	Reason  string    `json:"reason"`
}

// othersChanged is the reason a token's undo leaves the session's config
// changes alone: revisions name the person, not the token, so its own can't
// be told from theirs.
const othersChanged = "this session also holds changes made without this token, and kuso can't tell which configuration changes were the token's; undo them from the person's login ('kuso session undo')"

func (h *SessionsHandler) run(ctx context.Context, r *http.Request, session string, rows []audit.Entry, others, dryRun bool) *undoReport {
	rep := &undoReport{Session: session, DryRun: dryRun, Steps: []undoStep{}, NotUndone: []undoSkip{}}
	revs, err := h.DB.ListSessionRevisions(ctx, session)
	if err != nil {
		h.Logger.Error("session revisions", "err", err)
		rep.Stopped = true
		return rep
	}
	mine := func(db.Revision) bool { return true }
	if !anyonesSession(ctx, r) {
		mine = func(rv db.Revision) bool { return rv.Actor == auth.ActorName(ctx) || rv.Actor == auditUser(ctx) }
		revs = slices.DeleteFunc(revs, func(rv db.Revision) bool { return !mine(rv) })
	}
	dropped := others && len(revs) > 0
	if dropped {
		revs = nil
	}
	steps := planUndo(revs)
	for _, e := range rows {
		why := createdHint(e)
		if why == "" {
			why = binnedHint(e)
		}
		if why == "" && !secretWriteInSteps(e, steps) {
			why = notUndoable(e.Action)
		}
		if why != "" {
			rep.NotUndone = append(rep.NotUndone, undoSkip{At: e.Timestamp, Action: e.Action, Project: e.Pipeline, Service: e.App, Message: e.Message, Reason: why})
		}
	}
	if dropped {
		rep.NotUndone = append(rep.NotUndone, undoSkip{At: time.Now().UTC(), Action: "session", Message: "configuration changes", Reason: othersChanged})
	}
	h.nameEnvSteps(ctx, steps)
	// Checked for every step before any runs: each undo is itself a new
	// revision, which would otherwise read as someone else's later change.
	for i := range steps {
		if steps[i].Status == "planned" {
			if later := h.laterByOthers(ctx, session, mine, steps[i]); later != "" {
				steps[i].Status, steps[i].Reason = "refused", later
			}
		}
		if steps[i].Status == "planned" && steps[i].vars {
			steps[i].Changes = h.varChanges(ctx, steps[i])
		}
	}
	for _, st := range steps {
		if st.Status != "planned" || rep.Stopped {
			if rep.Stopped && st.Status == "planned" {
				st.Status, st.Reason = "skipped", "an earlier step failed"
			}
			rep.Steps = append(rep.Steps, st)
			continue
		}
		// A plan is worked out from the revisions alone: a dry run through
		// the router would leave an audit row for every step of every look.
		if dryRun {
			rep.Steps = append(rep.Steps, st)
			continue
		}
		code, msg := h.revert(r, st)
		switch {
		case code/100 == 2:
			st.Status = "undone"
			rep.Undone += st.Covers
		case code == http.StatusUnprocessableEntity || code == http.StatusForbidden || code == http.StatusNotImplemented:
			st.Status, st.Reason = "refused", msg
		default:
			st.Status, st.Reason = "failed", msg
			if !dryRun {
				rep.Stopped = true
			}
		}
		rep.Steps = append(rep.Steps, st)
	}
	return rep
}

// nameEnvSteps sets Shown on environment steps, and in summaries recorded
// before they named the group ("env production: …" for web-staging's env)
// puts the group in.
func (h *SessionsHandler) nameEnvSteps(ctx context.Context, steps []undoStep) {
	if h.Kube == nil {
		return
	}
	for i := range steps {
		st := &steps[i]
		if st.Kind != "environment" {
			continue
		}
		ns := projectNamespace(ctx, h.Kube, h.Namespace, st.Project)
		if ns == "" {
			continue
		}
		e, err := h.Kube.GetKusoEnvironment(ctx, ns, st.Project+"-"+st.Name)
		if err != nil {
			continue
		}
		svc, env := kube.EnvShownAs(st.Project, e)
		st.Shown = svc + "/" + env
		if _, suffix, ok := kube.ServiceEnvRef(st.Project, e); ok && suffix != env {
			if rest, cut := strings.CutPrefix(st.Summary, "env "+suffix+": "); cut {
				st.Summary = "env " + env + ": " + rest
			}
		}
	}
}

const noEarlierValue = "kuso kept no earlier value of this change; put it back from the resource's history ('kuso revision list') if you need to"

// planUndo turns a session's revisions (newest first) into undo steps in
// the order to run them. Variable changes to one resource collapse into
// one step on the oldest: undoing it restores the variables from before
// the session, the later ones included.
func planUndo(revs []db.Revision) []undoStep {
	type key struct{ project, kind, name string }
	oldestVar := map[key]int{}
	varCount := map[key]int{}
	for i, rv := range revs {
		if _, _, _, isVar := projects.RevisionUndoRef(rv.Snapshot); isVar {
			k := key{rv.Project, rv.Kind, rv.Name}
			oldestVar[k] = i
			varCount[k]++
		}
	}
	// A cron the session created and then deleted is gone: neither change
	// leaves anything to undo or to delete by hand.
	cronDeleted := map[key]int{}
	gone := map[int]bool{}
	for i, rv := range revs {
		k := key{rv.Project, rv.Kind, rv.Name}
		switch {
		case rv.Kind == "cron" && rv.Summary == "cron delete":
			cronDeleted[k] = i
		case rv.Kind == "cron" && strings.HasPrefix(rv.Summary, "cron create"):
			if d, ok := cronDeleted[k]; ok {
				gone[i], gone[d] = true, true
				delete(cronDeleted, k)
			}
		}
	}
	var out []undoStep
	emitted := map[key]bool{}
	for i, rv := range revs {
		if gone[i] {
			continue
		}
		st := undoStep{Revision: rv.ID, Project: rv.Project, Kind: rv.Kind, Name: rv.Name, Summary: rv.Summary, At: rv.CreatedAt, Covers: 1, Status: "planned"}
		if _, _, _, isVar := projects.RevisionUndoRef(rv.Snapshot); isVar {
			k := key{rv.Project, rv.Kind, rv.Name}
			if emitted[k] {
				continue
			}
			emitted[k], st.vars = true, true
			first := revs[oldestVar[k]]
			st.Revision, st.Summary, st.At, st.Covers = first.ID, first.Summary, first.CreatedAt, varCount[k]
			if st.Covers > 1 {
				st.Summary = strconv.Itoa(st.Covers) + " variable changes, from " + first.Summary
			}
			if _, _, undo, _ := projects.RevisionUndoRef(first.Snapshot); undo == "" {
				st.Status, st.Reason = "refused", noEarlierValue
			}
		} else if why := createdRevision(rv); why != "" {
			st.Status, st.Reason = "refused", why
		} else if _, ok := projects.UndoSnapshot(rv.Snapshot); rv.Kind != "service" || !ok {
			st.Status, st.Reason = "refused", noEarlierValue
		}
		out = append(out, st)
	}
	return out
}

// varChanges is what undoing a variable step does to each key, nil when it
// can't be worked out (the step itself then says why when it runs).
func (h *SessionsHandler) varChanges(ctx context.Context, st undoStep) []projects.VarUndoChange {
	if h.Vars == nil {
		return nil
	}
	rev, err := h.DB.GetRevision(ctx, st.Revision)
	if err != nil {
		return nil
	}
	service, env, ok := varTarget(rev)
	if !ok {
		return nil
	}
	run, err := varRunOf(ctx, h.DB, rev, true)
	if err != nil {
		return nil
	}
	plan, err := h.Vars.PlanVarUndo(ctx, rev.Project, service, env, run)
	if err != nil {
		return nil
	}
	changes, err := h.Vars.VarUndoChanges(ctx, plan)
	if err != nil {
		h.Logger.Warn("plan session variable undo", "revision", st.Revision, "err", err)
		return nil
	}
	return changes
}

// secretWriteInSteps: e is a service-wide secret write (secret set,
// generate, unset) whose variable change one of steps takes back. Those
// are recorded as variable revisions, so the undo removes a secret the
// session added and restores one it changed; an environment's own secret
// and a project-shared one keep no earlier value and stay as they are.
func secretWriteInSteps(e audit.Entry, steps []undoStep) bool {
	if !strings.HasPrefix(strings.ToLower(e.Action), "secret.") {
		return false
	}
	m := secretAuditEnvRE.FindStringSubmatch(e.Message)
	if m == nil {
		return false
	}
	if env, err := strconv.Unquote(m[1]); err != nil || env != "" {
		return false
	}
	return slices.ContainsFunc(steps, func(st undoStep) bool {
		return st.vars && st.Kind == "service" && st.Project == e.Pipeline && (st.Name == e.App || st.Project+"-"+st.Name == e.App)
	})
}

// secretAuditEnvRE reads the env=%q of a secret write's audit message.
var secretAuditEnvRE = regexp.MustCompile(` env=("(?:[^"\\]|\\.)*")`)

// laterByOthers names a change to the same resource made after the step by
// someone outside the session, or by a teammate under its label, "" when there is none: undoing over it
// would throw that change away.
func (h *SessionsHandler) laterByOthers(ctx context.Context, session string, mine func(db.Revision) bool, st undoStep) string {
	later, err := h.DB.RevisionsAfter(ctx, st.Project, st.Kind, st.Name, st.At)
	if err != nil {
		return "could not check for later changes: " + err.Error()
	}
	for _, rv := range later {
		if rv.Session != session || !mine(rv) {
			who := rv.Actor
			if who == "" {
				who = "someone"
			}
			return who + " changed " + st.Name + " afterwards (" + rv.Summary + ", " + rv.CreatedAt.UTC().Format(time.RFC3339) + "); undo it with 'kuso revision undo' if you mean to"
		}
	}
	return ""
}

// revert runs the revision undo as its own request through the router,
// with the caller's credentials and without the session header, so the
// undo is attributed to the caller and never joins the session it undoes.
func (h *SessionsHandler) revert(from *http.Request, st undoStep) (int, string) {
	path := "/api/projects/" + url.PathEscape(st.Project) + "/revisions/" + url.PathEscape(st.Revision) + "/revert?mode=undo"
	// A fresh context: the caller's carries its own route and claims, and
	// the step authenticates again from the copied headers.
	stepCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	in, err := http.NewRequestWithContext(stepCtx, http.MethodPost, path, http.NoBody)
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	in.Header = from.Header.Clone()
	in.Header.Del(actor.SessionHeader)
	in.Header.Del("Content-Length")
	// The reason of a refused step is pasted into the report as text.
	in.Header.Del("Accept-Encoding")
	in.Host, in.RemoteAddr = from.Host, from.RemoteAddr
	rec := &bufferedResponse{header: http.Header{}}
	h.API.ServeHTTP(rec, in)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	if rec.status/100 == 2 {
		return rec.status, ""
	}
	var env struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(rec.body.Bytes(), &env) == nil && env.Error != "" {
		return rec.status, env.Error
	}
	if msg := strings.TrimSpace(rec.body.String()); msg != "" {
		return rec.status, msg
	}
	return rec.status, "the revert answered HTTP " + strconv.Itoa(rec.status)
}

const keepsCreated = "undo doesn't remove what the session created; "

// createdHint says how to remove what an audited create made, "" for
// another change. Services and crons are named by their create revision
// (createdRevision) instead.
func createdHint(e audit.Entry) string {
	p := e.Pipeline
	switch e.Action {
	case "project.create":
		return keepsCreated + "delete it with 'kuso project delete " + p + "' (it goes to the recycle bin)"
	case "addon.create":
		return keepsCreated + "delete it with 'kuso project addon delete " + p + " " + e.App + "' (its data is kept unless --purge-data)"
	case "environment.create":
		return keepsCreated + "delete it with 'kuso environment delete " + p + " " + p + "-" + e.App + "-" + e.Phase + "'"
	case "envgroup.create":
		return keepsCreated + "delete it with 'kuso environment delete " + p + " " + e.Phase + "'"
	case "project.apply":
		return "a kuso.yaml apply (kuso apply, kuso launch): " + keepsCreated + "delete what it added with 'kuso service delete', 'kuso project addon delete' and 'kuso cron delete', or all of it with 'kuso project delete " + p + "' if the session created the project"
	}
	return ""
}

// binnedHint says how to restore what a delete moved to the recycle bin
// (moveToBin's audit row), "" for another change. A delete that skipped
// the bin is gone and keeps notUndoable's answer.
func binnedHint(e audit.Entry) string {
	kind, ok := strings.CutSuffix(e.Action, ".delete")
	if !ok || !strings.HasPrefix(e.Message, "moved "+kind+" ") || !strings.Contains(e.Message, " to the recycle bin") {
		return ""
	}
	name := e.App
	if kind == trash.KindProject {
		name = e.Pipeline
	}
	return "a delete into the recycle bin: undo doesn't bring it back, but 'kuso trash restore " + e.Pipeline + " " + kind + "/" + name + "' does, until the bin purges it"
}

// createdRevision says how to remove a service or cron the revision
// created, "" for another revision.
func createdRevision(rv db.Revision) string {
	switch {
	case rv.Kind == "service" && rv.Summary == "create":
		return keepsCreated + "delete it with 'kuso service delete " + rv.Project + " " + rv.Name + "' (it goes to the recycle bin)"
	case rv.Kind == "cron" && strings.HasPrefix(rv.Summary, "cron create"):
		var snap struct {
			Service string `json:"service"`
			Cron    string `json:"cron"`
		}
		_ = json.Unmarshal(rv.Snapshot, &snap)
		switch {
		case snap.Cron != "" && snap.Service != "":
			return keepsCreated + "delete it with 'kuso cron delete " + rv.Project + " " + snap.Service + " " + snap.Cron + "'"
		case snap.Cron != "":
			return keepsCreated + "delete it with 'kuso cron delete-project " + rv.Project + " " + snap.Cron + "'"
		}
		return keepsCreated + "delete it with 'kuso cron delete " + rv.Project + " <service> <name>', or 'kuso cron delete-project " + rv.Project + " <name>' for a project cron (" + rv.Name + " is <service>-<name> for a service cron; 'kuso cron list " + rv.Project + "' shows both)"
	}
	return ""
}

// notUndoable says why an audited change can't be taken back by a
// revision undo, "" for one that can or that changes nothing itself.
// readOnlyAction: the audit action records a look, not a change.
func readOnlyAction(action string) bool {
	a := strings.ToLower(action)
	return a == "mcp.tool" || a == "session.undo" || strings.HasSuffix(a, "_read") || strings.HasSuffix(a, "_query") ||
		strings.HasSuffix(a, ".read") || a == "project.export" || a == "addon.backup_download"
}

func notUndoable(action string) string {
	a := strings.ToLower(action)
	switch {
	case readOnlyAction(a):
		return ""
	case strings.Contains(a, "delete") || strings.Contains(a, "purge") || strings.Contains(a, "remove"):
		return "a delete: undo can't bring it back"
	case strings.Contains(a, "sql_write") || strings.HasPrefix(a, "run.") || a == "cron.run" ||
		strings.Contains(a, "restore") || strings.HasPrefix(a, "service.exec") || strings.HasPrefix(a, "service.shell") ||
		strings.HasPrefix(a, "service.terminal"):
		return "a data write or command: kuso can't know what it changed"
	case strings.HasPrefix(a, "build.") || a == "deploy":
		return "a build or deploy: roll back with 'kuso build rollback <project> <service> --previous'"
	case strings.HasPrefix(a, "secret.") || strings.HasPrefix(a, "sharedsecret."):
		return "a secret this undo doesn't take back (kuso keeps no earlier value of an environment's own or a project-shared secret): set it again if you need it back"
	case strings.HasPrefix(a, "token.") || strings.Contains(a, "password_rotate"):
		return "a credential change: issue or revoke it by hand"
	case strings.HasPrefix(a, "environment.overrides"):
		return "an environment override: kuso keeps no earlier value of it; put the setting back with 'kuso environment reset <project> <service> --env <env> <setting>' (or override it again)"
	case a == "service.restart" || a == "addon.restart" || a == "service.stop" || a == "service.start":
		return "a restart, stop or start: nothing to put back (start or stop it again)"
	}
	return ""
}

// resolveUsers turns stored user ids into usernames.
func (h *SessionsHandler) resolveUsers(ctx context.Context, sessions []audit.Session) {
	seen := map[string]string{}
	for i := range sessions {
		id := sessions[i].User
		name, ok := seen[id]
		if !ok {
			name = id
			if u, err := h.DB.FindUserByID(ctx, id); err == nil && u != nil && u.Username != "" {
				name = u.Username
			}
			seen[id] = name
		}
		sessions[i].User = name
	}
}

// bufferedResponse collects one in-process response.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *bufferedResponse) Header() http.Header { return w.header }

func (w *bufferedResponse) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *bufferedResponse) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.body.Len() > 1<<20 {
		return len(b), nil
	}
	return w.body.Write(b)
}
