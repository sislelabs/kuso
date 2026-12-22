// Package staged is the server copy of the web's staged service edits
// (features/staged in the web app): what an author changed on a service
// but hasn't deployed yet, kept per (project, service, author).
//
// Secret values are never stored. The browser already blanks the ones it
// marks sensitive; Sanitize repeats that by rule here, so a client that
// forgets can't land a credential in the table. A blanked value comes back
// marked lost and the deploy asks for it again. That beats encrypting it:
// an encrypted copy would still be a second home for the secret, outside
// the Secret's own access checks and audit trail, readable by any editor
// who can deploy and carried into every control-plane database backup.
package staged

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"kuso/server/internal/builds"
	"kuso/server/internal/redact"
)

// ErrInvalid is a body Sanitize refuses.
var ErrInvalid = errors.New("invalid staged changes")

// MaxBytes caps one service's staged edits.
const MaxBytes = 256 << 10

// writeOnlyFields are settings form fields that are credentials (the git
// token). They are dropped and reported lost.
var writeOnlyFields = map[string]bool{"repoToken": true}

var jsonNull = json.RawMessage("null")

// Data mirrors the web's StagedService. Parts the server doesn't need to
// inspect stay raw.
type Data struct {
	Env             *Env            `json:"env,omitempty"`
	Settings        *Settings       `json:"settings,omitempty"`
	HealthcheckTest json.RawMessage `json:"healthcheckTest,omitempty"`
}

type Env struct {
	Set   []EnvSet   `json:"set"`
	Unset []EnvUnset `json:"unset"`
}

// EnvSet.Before is three-state in the web: null (a new variable), a
// string (the deployed value), or absent (not visible to the editor).
type EnvSet struct {
	Name      string          `json:"name"`
	Value     string          `json:"value"`
	Before    json.RawMessage `json:"before,omitempty"`
	Sensitive bool            `json:"sensitive"`
	Lost      bool            `json:"lost,omitempty"`
}

type EnvUnset struct {
	Name      string          `json:"name"`
	Before    json.RawMessage `json:"before,omitempty"`
	Sensitive bool            `json:"sensitive"`
}

type Settings struct {
	Fields map[string]json.RawMessage `json:"fields"`
	Base   map[string]json.RawMessage `json:"base"`
	Lost   []string                   `json:"lost,omitempty"`
}

// Empty reports whether nothing is staged.
func (d Data) Empty() bool {
	env := d.Env != nil && (len(d.Env.Set) > 0 || len(d.Env.Unset) > 0)
	settings := d.Settings != nil && (len(d.Settings.Fields) > 0 || len(d.Settings.Lost) > 0)
	return !env && !settings
}

// Sanitize parses a body and returns it with every secret-looking value
// blanked, ready to store.
func Sanitize(raw []byte) (Data, error) {
	if len(raw) > MaxBytes {
		return Data{}, fmt.Errorf("%w: more than %d KiB", ErrInvalid, MaxBytes>>10)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var d Data
	if err := dec.Decode(&d); err != nil {
		return Data{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if d.Env != nil {
		for i := range d.Env.Set {
			e := &d.Env.Set[i]
			if e.Name == "" {
				return Data{}, fmt.Errorf("%w: a variable has no name", ErrInvalid)
			}
			if e.Sensitive || e.Lost || secretValue(e.Name, e.Value) || secretBefore(e.Name, e.Before) {
				e.Sensitive = true
				e.Lost = true
				e.Value = ""
				e.Before = keepNullOnly(e.Before)
			}
		}
		for i := range d.Env.Unset {
			u := &d.Env.Unset[i]
			if u.Name == "" {
				return Data{}, fmt.Errorf("%w: a removal has no name", ErrInvalid)
			}
			if u.Sensitive || secretBefore(u.Name, u.Before) {
				u.Sensitive = true
				u.Before = nil
			}
		}
		if d.Env.Set == nil {
			d.Env.Set = []EnvSet{}
		}
		if d.Env.Unset == nil {
			d.Env.Unset = []EnvUnset{}
		}
	}
	if s := d.Settings; s != nil {
		lost := map[string]bool{}
		for _, k := range s.Lost {
			lost[k] = true
		}
		for k := range writeOnlyFields {
			if _, ok := s.Fields[k]; ok {
				delete(s.Fields, k)
				lost[k] = true
			}
			delete(s.Base, k)
		}
		s.Lost = s.Lost[:0]
		for k := range lost {
			s.Lost = append(s.Lost, k)
		}
		if s.Fields == nil {
			s.Fields = map[string]json.RawMessage{}
		}
		if s.Base == nil {
			s.Base = map[string]json.RawMessage{}
		}
	}
	return d, nil
}

// Redact is a teammate's view of someone else's staged edits for a caller
// who may not read variable values (secrets:read): names stay, every
// value and deployed value goes, and the sets are marked lost so
// continuing them asks for the values. Build args are treated alike, and so
// is a command that holds a credential.
func Redact(d Data) Data {
	if s := d.Settings; s != nil {
		out := Settings{Fields: maps.Clone(s.Fields), Base: maps.Clone(s.Base), Lost: slices.Clone(s.Lost)}
		for _, f := range []string{"buildArgs", "startCommand", "releaseCommand", "staticBuildCmd"} {
			_, edited := s.Fields[f]
			if f != "buildArgs" && !holdsCredential(s.Fields[f]) && !holdsCredential(s.Base[f]) {
				continue
			}
			delete(out.Fields, f)
			delete(out.Base, f)
			if edited && !slices.Contains(out.Lost, f) {
				out.Lost = append(out.Lost, f)
			}
		}
		d.Settings = &out
	}
	if d.Env == nil {
		return d
	}
	env := Env{Set: make([]EnvSet, len(d.Env.Set)), Unset: make([]EnvUnset, len(d.Env.Unset))}
	for i, e := range d.Env.Set {
		env.Set[i] = EnvSet{Name: e.Name, Before: keepNullOnly(e.Before), Sensitive: true, Lost: true}
	}
	for i, u := range d.Env.Unset {
		env.Unset[i] = EnvUnset{Name: u.Name, Sensitive: true}
	}
	d.Env = &env
	return d
}

func holdsCredential(command json.RawMessage) bool {
	var s string
	return json.Unmarshal(command, &s) == nil && redact.Command(s) != s
}

func secretValue(name, value string) bool {
	return builds.IsCredentialLiteral(name, value)
}

func secretBefore(name string, before json.RawMessage) bool {
	var v string
	if len(before) == 0 || json.Unmarshal(before, &v) != nil {
		return builds.IsSensitiveBuildEnvKey(name)
	}
	return builds.IsCredentialLiteral(name, v)
}

// keepNullOnly keeps "new variable" (null) and drops a deployed value.
func keepNullOnly(before json.RawMessage) json.RawMessage {
	if bytes.Equal(bytes.TrimSpace(before), jsonNull) {
		return jsonNull
	}
	return nil
}
