package notify

import (
	"strings"

	cmdredact "kuso/server/internal/redact"
)

// sanitize is what every event goes through before it is stored or sent. Log
// lines and error messages quote what the app printed, and a channel or the
// feed is read by people who may not read the project's secrets. Extra is left
// alone: closing rows are matched on it.
func sanitize(e Event) Event {
	e.Severity = normalizeSeverity(e.Severity)
	clean := func(s string) string { return cmdredact.Log(storable(s)) }
	e.Title, e.Project, e.Service, e.Env, e.URL = storable(e.Title), storable(e.Project), storable(e.Service), storable(e.Env), storable(e.URL)
	e.Body, e.Description, e.LogTail = clean(e.Body), clean(e.Description), clean(e.LogTail)
	if e.Extra != nil {
		extra := make(map[string]string, len(e.Extra))
		for k, v := range e.Extra {
			extra[storable(k)] = storable(v)
		}
		e.Extra = extra
	}
	if e.Fields != nil {
		fields := make([]EventField, len(e.Fields))
		for i, f := range e.Fields {
			f.Name, f.Value = storable(f.Name), clean(f.Value)
			fields[i] = f
		}
		e.Fields = fields
	}
	if e.Classification != nil {
		c := *e.Classification
		c.Summary, c.LineHint = clean(c.Summary), clean(c.LineHint)
		e.Classification = &c
	}
	return e
}

// storable drops what Postgres has no text for, NUL and broken UTF-8.
func storable(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "")
}
