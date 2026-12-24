package notify

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"kuso/server/internal/db"
)

// extraCloses names the feed rows an event ends, by id, for problems its own
// project, service and environment don't identify (db.attentionPredicate).
const extraCloses = "closes"

// openIDs lists the open rows of project ("" = the platform) of these types
// that ends picks, as an extraCloses value.
func (d *Dispatcher) openIDs(ctx context.Context, project string, types []EventType, ends func(db.NotificationEvent) bool) (string, error) {
	if d == nil || d.db == nil {
		return "", nil
	}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = string(t)
	}
	if err := d.flushOwed(ctx); err != nil {
		return "", err
	}
	open, err := d.db.ListOpenNotificationEventsInProject(ctx, project, names)
	if err != nil {
		return "", err
	}
	var ids []string
	for _, o := range open {
		if ends(o) {
			ids = append(ids, strconv.FormatInt(o.ID, 10))
		}
	}
	return strings.Join(ids, ","), nil
}

// emitCloses puts e in the feed, and in no channel, as the end of the open
// rows ends picks. It does nothing when there are none.
func (d *Dispatcher) emitCloses(ctx context.Context, e Event, types []EventType, ends func(db.NotificationEvent) bool) error {
	ids, err := d.openIDs(ctx, e.Project, types, ends)
	if err != nil || ids == "" {
		return err
	}
	e.Severity, e.Audience, e.Extra = "info", AudienceFeedOnly, map[string]string{extraCloses: ids}
	return d.EmitDurable(e)
}

// AllOpen lists every event that still needs attention.
func (d *Dispatcher) AllOpen(ctx context.Context) ([]db.NotificationEvent, error) {
	if d == nil || d.db == nil {
		return nil, nil
	}
	if err := d.flushOwed(ctx); err != nil {
		return nil, err
	}
	return d.db.ListAllOpenNotificationEvents(ctx)
}

// CloseRows puts e in the feed, and in no channel, as the end of these rows.
// It is for problems found to be over long after the fact, or whose subject is
// gone: nobody waits for that message.
func (d *Dispatcher) CloseRows(e Event, rows []db.NotificationEvent) error {
	if d == nil || len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = strconv.FormatInt(r.ID, 10)
	}
	extra := map[string]string{extraCloses: strings.Join(ids, ",")}
	for k, v := range e.Extra {
		extra[k] = v
	}
	e.Severity, e.Audience, e.Extra = "info", AudienceFeedOnly, extra
	return d.EmitDurable(e)
}

// PreviewRemoved ends the open problems of a preview that is gone: env is its
// group ("preview-pr-12"), services the ones it was removed for. No deploy of
// it will ever follow, and a production deploy says nothing about it.
func (d *Dispatcher) PreviewRemoved(ctx context.Context, project, env string, services []string) error {
	msg := "Its open problems are closed with it."
	return d.emitCloses(ctx, Event{
		Type: EventPreviewReclaimed, Project: project, Env: env, URL: projectURL(project),
		Title: "◼ Preview removed · " + Scope(project, "", env), Description: msg, Body: msg,
	}, []EventType{EventBuildFailed, EventBuildCancelled, EventDeployBlocked, EventDeployRegressed, EventRunFailed, EventPodCrashed, EventPreviewReclaimSoon},
		func(o db.NotificationEvent) bool {
			return (o.Service == "" || slices.Contains(services, o.Service)) &&
				!slices.ContainsFunc(o.FailedEnvs(), func(e string) bool { return e != env })
		})
}

// CollationClean ends the open "indexes need a rebuild" of an addon.
func (d *Dispatcher) CollationClean(ctx context.Context, project, addon string) error {
	msg := "Its indexes match the image's text sort order."
	return d.emitCloses(ctx, Event{
		Type: EventAddonImageUpdated, Project: project, URL: projectURL(project),
		Title: "✓ Postgres indexes rebuilt · " + Scope(project, addon, ""), Description: msg, Body: msg,
	}, []EventType{EventAddonImageUpdated}, func(o db.NotificationEvent) bool {
		return o.Extra["addon"] == addon && (o.Extra["reindex"] != "" || strings.Contains(o.Title, "indexes need a rebuild"))
	})
}

// PushEvent identifies what a git host sent: Key is what it is about (one pull
// request, or one ref of a repo), ID the delivery, "" when the host has none.
type PushEvent struct{ Source, Key, ID string }

// Extra is what PushHandled finds the failed event by.
func (p PushEvent) Extra() map[string]string {
	return map[string]string{"pushKey": p.Key, "delivery": p.ID}
}

// PushHandled ends an open "delivery failed" that the same delivery, sent
// again, or a later one about the same thing has made up for. Rows from
// before v0.58.1 name the delivery only in the body.
func (d *Dispatcher) PushHandled(ctx context.Context, p PushEvent) error {
	msg := "A later delivery for the same pull request or branch went through."
	return d.emitCloses(ctx, Event{
		Type: EventBuildSucceeded, Title: "✓ " + p.Source + " delivery handled", Description: msg, Body: msg,
	}, []EventType{EventBuildFailed}, func(o db.NotificationEvent) bool {
		return p.Key != "" && o.Extra["pushKey"] == p.Key || p.ID != "" && (o.Extra["delivery"] == p.ID ||
			strings.HasPrefix(o.Body, "kuso could not finish handling ") && strings.Contains(o.Body, " delivery "+p.ID+": "))
	})
}

// CloseMistypedRuns adds to a succeeded run's event the open failures it is
// the corrected command of. The same command closes by itself.
func (d *Dispatcher) CloseMistypedRuns(ctx context.Context, e *Event) error {
	ran := e.Extra["command"]
	if ran == "" {
		return nil
	}
	ids, err := d.openIDs(ctx, e.Project, []EventType{EventRunFailed}, func(o db.NotificationEvent) bool {
		return o.Service == e.Service && o.Extra["env"] == e.Env && corrects(ran, o.Extra["command"], o.Body)
	})
	if err == nil && ids != "" {
		e.Extra[extraCloses] = ids
	}
	return err
}

// corrects reports whether ran is the command that failed was meant to be. A
// different command that worked says nothing about the one that didn't, so
// it takes a slip in one word, or a program that was never found and then
// was, with the same arguments ("prisma migrate", "npx prisma migrate").
func corrects(ran, failed, why string) bool {
	if failed == "" || strings.HasSuffix(failed, "…") || strings.HasSuffix(ran, "…") {
		return false
	}
	was, is := strings.Fields(failed), strings.Fields(ran)
	notFound := strings.HasPrefix(why, "the command could not be started") || strings.HasSuffix(why, "exited with code 127")
	if notFound && len(is) >= len(was) {
		tail := is[len(is)-len(was):]
		if path.Base(tail[0]) == path.Base(was[0]) && slices.Equal(tail[1:], was[1:]) {
			return true
		}
	}
	if len(was) != len(is) {
		return false
	}
	at := -1
	for i := range was {
		if was[i] == is[i] {
			continue
		}
		if at >= 0 {
			return false
		}
		at = i
	}
	return at >= 0 && slip(was[at], is[at], notFound && at == 0)
}

// slip reports whether a is b with one letter missing, extra, wrong or
// swapped. A short part ("import-eu", "tenant-b") or a digit that differs is
// more likely another target than a typo, unless short is set.
func slip(a, b string, short bool) bool {
	sep := func(r rune) bool { return strings.ContainsRune("-_:/.=,", r) }
	as, bs := strings.FieldsFunc(a, sep), strings.FieldsFunc(b, sep)
	if len(as) != len(bs) {
		return false
	}
	diff := -1
	for i := range as {
		if as[i] == bs[i] {
			continue
		}
		if diff >= 0 {
			return false
		}
		diff = i
	}
	if diff < 0 || !short && min(utf8.RuneCountInString(as[diff]), utf8.RuneCountInString(bs[diff])) < 5 {
		return false
	}
	x, y := []rune(as[diff]), []rune(bs[diff])
	for len(x) > 0 && len(y) > 0 && x[0] == y[0] {
		x, y = x[1:], y[1:]
	}
	for len(x) > 0 && len(y) > 0 && x[len(x)-1] == y[len(y)-1] {
		x, y = x[:len(x)-1], y[:len(y)-1]
	}
	if strings.ContainsAny(string(x)+string(y), "0123456789") {
		return false
	}
	return len(x) <= 1 && len(y) <= 1 || len(x) == 2 && len(y) == 2 && x[0] == y[1] && x[1] == y[0]
}
