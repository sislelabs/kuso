package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
)

// decodeStrict reads a request body into out and refuses a field out doesn't
// have, so a misspelled setting is a 400 naming it instead of a success that
// changed nothing. Every handler that takes a body of ours reads it with
// this; a payload someone else defines (webhooks, OAuth) keeps
// json.NewDecoder.
//
// A field a shipped client sends and the handler has no use for is declared
// on the request type as ignored.
//
// A NUL in a string is refused too: neither Postgres text nor an environment
// variable can hold one.
func decodeStrict(body io.Reader, out any) error {
	raw, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if hasNUL(raw) {
		return errNUL
	}
	if f := onDecode.Load(); f != nil {
		(*f)(reflect.TypeOf(out).Elem())
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

var onDecode atomic.Pointer[func(reflect.Type)]

// OnDecodeForTesting calls f with the type of every request body read from
// now on, so a test can ask a route what it takes. nil stops it.
func OnDecodeForTesting(f func(reflect.Type)) {
	if f == nil {
		onDecode.Store(nil)
		return
	}
	onDecode.Store(&f)
}

var errNUL = errors.New("the body contains a NUL character")

// hasNUL reports a \u0000 escape in JSON, the only way to write a NUL there.
// In \\u0000 the backslash itself is escaped.
func hasNUL(raw []byte) bool {
	for i := 0; i+6 <= len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if string(raw[i:i+6]) == `\u0000` {
			return true
		}
		i++
	}
	return false
}

// ignored is a request field that is accepted and not read.
type ignored struct{}

func (ignored) UnmarshalJSON([]byte) error { return nil }

// decodeJSON is decodeStrict with a 1 MiB cap. MaxBytesReader gets w so an
// oversize body also closes the connection.
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	defer body.Close()
	return decodeStrict(body, out)
}

// badBody is the 400 text for a handler that answers a bad body with a hint
// of its own: the hint, plus the reason when it was a field name or a NUL.
func badBody(err error, hint string) string {
	if err == nil || !errors.Is(err, errNUL) && !strings.Contains(err.Error(), "unknown field") {
		return hint
	}
	return hint + ": " + err.Error()
}
