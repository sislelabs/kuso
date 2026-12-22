package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// decodeStrict reads a request body into out and refuses a field out doesn't
// have, so a misspelled setting is a 400 naming it instead of a success that
// changed nothing. Every handler that takes a body of ours reads it with
// this; a payload someone else defines (webhooks, OAuth) keeps
// json.NewDecoder.
//
// A field a shipped client sends and the handler has no use for is declared
// on the request type as ignored.
func decodeStrict(body io.Reader, out any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	return dec.Decode(out)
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
// of its own: the hint, plus the field name when that is what was wrong.
func badBody(err error, hint string) string {
	if err == nil || errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "unknown field") {
		return hint
	}
	return hint + ": " + err.Error()
}
