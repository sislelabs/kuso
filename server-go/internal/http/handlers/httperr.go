package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/audit"
	"kuso/server/internal/httperr"
)

// writeErr is THE error writer for the HTTP API. Every error response
// is a JSON envelope:
//
//	{"error": "<human-readable message>", "code": "<machine code>", "requestId": "<id>"}
//
// so the web client, CLI, MCP server and scripts all parse one shape
// instead of sniffing free text. The message is the same string that
// used to go through http.Error — content is preserved, only the
// framing changed. Extra structured fields (e.g. the shadowed-secret
// hint) ride along via writeErrExtra without breaking the envelope.
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeErrCode(w, status, msg, errCode(status))
}

// writeErrCode writes the envelope with an explicit machine code,
// for the cases where the code carries more than the status does
// (e.g. "shadowed" on a 409).
func writeErrCode(w http.ResponseWriter, status int, msg, code string) {
	writeErrExtra(w, status, msg, code, nil)
}

// writeErrExtra appends extra structured fields to the envelope.
// "error", "code" and "requestId" are reserved — extras never override them.
func writeErrExtra(w http.ResponseWriter, status int, msg, code string, extra map[string]any) {
	httperr.WriteExtra(w, status, msg, code, extra)
}

// errCode derives the machine `code` from the HTTP status.
func errCode(status int) string { return httperr.Code(status) }

// notFoundMsg builds the 404 message. When the wrapped error carries
// more than the bare sentinel ("projects: not found: service p/s"),
// pass it through — same courtesy conflicts already get. Otherwise
// name the resource kind so a route with four path params doesn't
// answer with an anonymous "not found".
func notFoundMsg(err, sentinel error, kind string) string {
	if err != nil && sentinel != nil && err.Error() != sentinel.Error() {
		return err.Error()
	}
	if kind == "" {
		kind = "resource"
	}
	return kind + " not found"
}

// kindFromOp extracts the resource kind from a fail-helper op string
// ("get service" → "service"). Ops are verb-first by convention, so
// the last token is the noun.
func kindFromOp(op string) string {
	if i := strings.LastIndexByte(op, ' '); i >= 0 && i+1 < len(op) {
		return op[i+1:]
	}
	if op != "" {
		return op
	}
	return "resource"
}

// kubeErrStatus maps a Kubernetes API error the caller caused to a 4xx:
// Invalid/BadRequest (a CR the schema rejects) -> 400, Conflict/
// AlreadyExists -> 409. ok is false for anything else, which stays a
// server fault. The kube message names the field, so it is passed through.
func kubeErrStatus(err error) (status int, ok bool) {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return http.StatusBadRequest, true
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		return http.StatusConflict, true
	}
	return 0, false
}

// queryDryRun reads ?dryRun: true or 1 validates and describes the change
// and writes nothing; false, 0 or no parameter makes it. Anything else is
// answered with a 400 (ok is false), since a preview misread as the real
// thing makes the change.
func queryDryRun(w http.ResponseWriter, r *http.Request) (dry, ok bool) {
	vals, err := dryRunValues(r)
	switch {
	case err != nil:
		writeErr(w, http.StatusBadRequest, "bad query: "+err.Error())
		return false, false
	case len(vals) == 0:
		return false, true
	case len(vals) == 1 && (vals[0] == "true" || vals[0] == "1"):
		audit.NothingToLog(r.Context())
		return true, true
	case len(vals) == 1 && (vals[0] == "false" || vals[0] == "0"):
		return false, true
	}
	writeErr(w, http.StatusBadRequest, "dryRun must be given once, as true or false (1 or 0)")
	return false, false
}

// dryRunValues are the values of dryRun in the query, in any spelling of
// the name's case. The error is a query that can't be read in full, where
// url.URL.Query leaves parts out silently.
func dryRunValues(r *http.Request) ([]string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	var vals []string
	for k, v := range q {
		if strings.EqualFold(k, "dryRun") {
			vals = append(vals, v...)
		}
	}
	return vals, nil
}

// RefuseUnsupportedDryRun refuses ?dryRun=true on a change that has no
// preview (supported lists the ones that do, as "METHOD pattern"), rather
// than making it.
func RefuseUnsupportedDryRun(supported map[string]string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			rc := chi.RouteContext(r.Context())
			if rc == nil || supported[r.Method+" "+rc.RoutePattern()] != "" || IsConsolePath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			if dry, ok := queryDryRun(w, r); !ok {
				return
			} else if dry {
				writeErr(w, http.StatusBadRequest, "this request has no dry run, so nothing was done; send it without dryRun to make the change")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// timedOutMsg fits reads and changes: fail helpers don't know which it was.
// It must not say the change was lost for certain, since a write can land
// after kuso stopped waiting for the answer.
const timedOutMsg = "the cluster did not answer in time; a change was not saved, or could not be confirmed as saved: check it, then try again"

// writeTimedOut answers 504 when err is the cluster not answering within the
// request's budget. false means err is something else and nothing was written.
func writeTimedOut(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) &&
		!apierrors.IsTimeout(err) && !apierrors.IsServerTimeout(err) {
		return false
	}
	writeErr(w, http.StatusGatewayTimeout, timedOutMsg)
	return true
}
