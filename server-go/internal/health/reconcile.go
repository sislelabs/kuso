package health

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

const (
	// closeOverEvery paces closeOver.
	closeOverEvery = 5 * time.Minute
	// goneAfter: a problem may be reported moments before its environment
	// or cron exists.
	goneAfter = 10 * time.Minute
)

// Feed reads and closes the events that need attention (*notify.Dispatcher).
type Feed interface {
	AllOpen(ctx context.Context) ([]db.NotificationEvent, error)
	CloseRows(e notify.Event, rows []db.NotificationEvent) error
}

// closeOver closes, without a message, the events no recovery will ever
// close: about something that was deleted, or about a crash or platform
// component whose episode ended without one (stopped for longer than
// CrashAlertCooldown, or alerted by a server that forgot it).
func (w *Watcher) closeOver(ctx context.Context) {
	now := w.clock()
	if now.Sub(w.closedOver) < closeOverEvery || (w.Store != nil && !w.restored) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var feed Feed = w.Notify
	if w.Feed != nil {
		feed = w.Feed
	}
	// Read before the cluster: what an event names existed by then.
	open, err := feed.AllOpen(ctx)
	if err != nil {
		w.Logger.Warn("health: read open events", "err", err)
		return
	}
	w.closedOver = now
	if len(open) == 0 {
		return
	}
	have, err := w.listSubjects(ctx)
	if err != nil {
		w.Logger.Warn("health: list what the open events are about", "err", err)
		return
	}
	crashes, err := w.crashStates(ctx)
	if err != nil {
		w.Logger.Warn("health: list pods", "err", err)
		return
	}

	type closing struct {
		event notify.Event
		rows  []db.NotificationEvent
	}
	var out []*closing
	add := func(e notify.Event, row db.NotificationEvent) {
		for _, c := range out {
			if c.event.Title == e.Title {
				c.rows = append(c.rows, row)
				return
			}
		}
		out = append(out, &closing{e, []db.NotificationEvent{row}})
	}
	gone := map[string]*closing{}
	names := map[string][]string{}
	for _, row := range open {
		if name := have.missing(row); name != "" {
			if time.Since(row.CreatedAt) < goneAfter {
				continue
			}
			if gone[row.Project] == nil {
				gone[row.Project] = &closing{}
			}
			gone[row.Project].rows = append(gone[row.Project].rows, row)
			if !slices.Contains(names[row.Project], name) {
				names[row.Project] = append(names[row.Project], name)
			}
			continue
		}
		switch notify.EventType(row.Type) {
		case notify.EventPodCrashed, notify.EventAddonCrashed:
			env, service := row.Extra["env"], row.Service
			if row.Type == string(notify.EventAddonCrashed) {
				env, service = "", row.Extra["addon"]
			}
			switch crashes.of(row.Type, row.Project, service, env) {
			case crashHealthy:
				add(notify.ProblemsOver(row.Project, service, env, "It has been running without a crash since."), row)
			case crashNoPods:
				add(notify.ProblemsOver(row.Project, service, env, "It isn't running any more."), row)
			}
		case notify.EventPlatformUnhealthy:
			if w.platformFine[row.Extra["component"]] {
				add(notify.PlatformRecovered(row.Extra["component"], 0), row)
			}
		}
	}
	for project, c := range gone {
		sort.Strings(names[project])
		c.event = notify.SubjectsRemoved(project, names[project])
		out = append(out, c)
	}
	for _, c := range out {
		if err := feed.CloseRows(c.event, c.rows); err != nil {
			w.Logger.Warn("health: close events", "title", c.event.Title, "err", err)
			w.closedOver = time.Time{}
		}
	}
}

// subjects is what exists, as "project/name".
type subjects struct {
	projects, services, envs, addons, crons map[string]bool
}

// listSubjects asks the apiserver: a cache that is behind would make
// something look deleted.
func (w *Watcher) listSubjects(ctx context.Context) (subjects, error) {
	s := subjects{map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}}
	put := func(m map[string]bool, project, name string) {
		m[project+"/"+name] = true
		m[project+"/"+strings.TrimPrefix(name, project+"-")] = true
	}
	projects, err := w.Kube.ListKusoProjectsLive(ctx, "")
	if err != nil {
		return s, err
	}
	for _, p := range projects {
		s.projects[p.Name] = true
	}
	services, err := w.Kube.ListKusoServicesLive(ctx, "", nil)
	if err != nil {
		return s, err
	}
	for _, x := range services {
		put(s.services, x.Spec.Project, x.Name)
	}
	envs, err := w.Kube.ListKusoEnvironmentsLive(ctx, "", nil)
	if err != nil {
		return s, err
	}
	for _, e := range envs {
		service := strings.TrimPrefix(e.Spec.Service, e.Spec.Project+"-")
		suffix := strings.TrimPrefix(e.Name, e.Spec.Project+"-"+service+"-")
		for _, name := range []string{e.Labels[kube.LabelEnv], e.Spec.Kind, suffix, "preview-" + suffix} {
			if name != "" {
				s.envs[e.Spec.Project+"/"+name] = true
				s.envs[e.Spec.Project+"/"+service+"/"+name] = true
			}
		}
	}
	addons, err := w.Kube.ListKusoAddonsLive(ctx, "", nil)
	if err != nil {
		return s, err
	}
	for _, a := range addons {
		put(s.addons, a.Spec.Project, a.Name)
	}
	crons, err := w.Kube.ListKusoCronsLive(ctx, "", nil)
	if err != nil {
		return s, err
	}
	for _, c := range crons {
		put(s.crons, c.Spec.Project, c.Name)
	}
	return s, nil
}

// missing names what a row is about when that no longer exists.
func (s subjects) missing(row db.NotificationEvent) string {
	p := row.Project
	if p == "" {
		return ""
	}
	if !s.projects[p] {
		return p
	}
	service := strings.TrimPrefix(row.Service, p+"-")
	if service != "" && !s.services[p+"/"+service] {
		return p + "/" + service
	}
	if cron := row.Extra["cron"]; cron != "" && !s.crons[p+"/"+cron] {
		return p + "/" + cron
	}
	if addon := row.Extra["addon"]; addon != "" && !s.addons[p+"/"+addon] {
		return p + "/" + addon
	}
	listed := row.Extra["envs"]
	if listed == "" {
		listed = row.Extra["env"]
	}
	if listed == "" {
		return ""
	}
	scope := p + "/"
	if service != "" {
		scope += service + "/"
	}
	for _, env := range strings.Split(listed, ",") {
		if s.envs[scope+env] {
			return ""
		}
	}
	return scope + listed
}

type crashState int

const (
	crashUnknown crashState = iota
	crashHealthy
	crashNoPods
)

// crashScope is what a crash event is about; service holds an addon's name.
type crashScope struct {
	typ, project, service, env string
}

type crashStates struct {
	// busy: crashing, waiting out its recovery, or not ready.
	busy, ready map[crashScope]bool
}

func (w *Watcher) crashStates(ctx context.Context) (crashStates, error) {
	s := crashStates{map[crashScope]bool{}, map[crashScope]bool{}}
	pods, err := w.Kube.ListProjectPods(ctx)
	if err != nil {
		return s, err
	}
	envs := map[string]string{}
	for _, p := range pods {
		if ownedByJob(p) {
			continue
		}
		key, project := crashKey(p), p.Labels[kube.LabelProject]
		var scope crashScope
		if addon, ok := addonOfKey(key, project); ok {
			scope = crashScope{string(notify.EventAddonCrashed), project, addon, ""}
		} else {
			service := podServiceShort(p)
			env, ok := envs[key]
			if !ok {
				env = w.podEnvName(ctx, p, service)
				envs[key] = env
			}
			scope = crashScope{string(notify.EventPodCrashed), project, service, env}
		}
		if podBadReason(p) == "" && podReady(p) {
			s.ready[scope] = true
		} else {
			s.busy[scope] = true
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, ep := range w.crashSeen {
		if addon, ok := addonOfKey(key, ep.project); ok {
			s.busy[crashScope{string(notify.EventAddonCrashed), ep.project, addon, ""}] = true
		} else {
			s.busy[crashScope{string(notify.EventPodCrashed), ep.project, ep.service, ep.env}] = true
		}
	}
	return s, nil
}

// of is the state of one scope; an empty env of a service means all of them.
func (s crashStates) of(typ, project, service, env string) crashState {
	in := func(m map[crashScope]bool) bool {
		for k := range m {
			if k.typ == typ && k.project == project && k.service == service && (env == "" || k.env == env) {
				return true
			}
		}
		return false
	}
	switch {
	case in(s.busy):
		return crashUnknown
	case in(s.ready):
		return crashHealthy
	}
	return crashNoPods
}

// addonOfKey is the short name of the addon a crashKey is about.
func addonOfKey(key, project string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "addon:")
	if !ok {
		return "", false
	}
	return strings.TrimPrefix(rest[strings.LastIndex(rest, "/")+1:], project+"-"), true
}
