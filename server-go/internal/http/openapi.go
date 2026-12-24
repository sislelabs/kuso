package http

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/httperr"
	"kuso/server/internal/version"
)

// The OpenAPI document is generated from the mounted routes and the scope
// table, so it can't list a route that doesn't exist or miss one that does.
// Handlers don't declare their bodies; oaBodies and oaResponses type the
// common ones.

type oaDoc struct {
	OpenAPI    string                            `json:"openapi"`
	Info       oaInfo                            `json:"info"`
	Servers    []oaServer                        `json:"servers"`
	Security   []map[string][]string             `json:"security"`
	Paths      map[string]map[string]oaOperation `json:"paths"`
	Components oaComponents                      `json:"components"`
}

type oaInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

type oaServer struct {
	URL string `json:"url"`
}

type oaOperation struct {
	OperationID string        `json:"operationId"`
	Summary     string        `json:"summary"`
	Tags        []string      `json:"tags"`
	Parameters  []oaParameter `json:"parameters,omitempty"`
	RequestBody *oaBody       `json:"requestBody,omitempty"`
	// Responses: the wildcard success and the error envelope.
	Responses map[string]oaResponse `json:"responses"`
	// Security overrides the document default; empty = no session needed.
	Security *[]map[string][]string `json:"security,omitempty"`
	// ScopedToken is the access a scoped API token needs ("read",
	// "deploy", "full"), or "refused". Empty on public routes.
	ScopedToken string `json:"x-kuso-scoped-token,omitempty"`
	// Editor is where a project editor may make the change: "anywhere",
	// "non-production" or "nowhere". Empty on reads and outside projects.
	Editor    string `json:"x-kuso-editor,omitempty"`
	WebSocket bool   `json:"x-kuso-websocket,omitempty"`
	// DryRun is the query that makes this write a preview: it runs every
	// check, answers what would change, and writes nothing.
	DryRun string `json:"x-kuso-dry-run,omitempty"`
	// Clients is the route's entry in clientCoverage.
	Clients string `json:"x-kuso-clients,omitempty"`
}

// oaDryRun are the writes that preview with a query parameter.
var oaDryRun = map[string]string{
	"POST /api/projects/{project}/apply":                      "dryRun=1",
	"POST /api/projects/{project}/services/{service}/changes": "dryRun=true",
	"PATCH /api/projects/{project}/addons/{addon}":            "dryRun=true",
	"POST /api/projects/{project}/revisions/{id}/revert":      "dryRun=true",
	"POST /api/admin/restore/state":                           "dryRun=true",
	"POST /api/sessions/{session}/undo":                       "dryRun=true",
}

type oaParameter struct {
	Name     string   `json:"name"`
	In       string   `json:"in"`
	Required bool     `json:"required"`
	Schema   oaSchema `json:"schema"`
}

type oaBody struct {
	Content map[string]oaMedia `json:"content"`
}

type oaResponse struct {
	Description string             `json:"description,omitempty"`
	Content     map[string]oaMedia `json:"content,omitempty"`
	Ref         string             `json:"$ref,omitempty"`
}

type oaMedia struct {
	Schema oaSchema `json:"schema"`
}

type oaSchema struct {
	Type       string              `json:"type,omitempty"`
	Properties map[string]oaSchema `json:"properties,omitempty"`
	Items      *oaSchema           `json:"items,omitempty"`
	Required   []string            `json:"required,omitempty"`
	Ref        string              `json:"$ref,omitempty"`
}

type oaComponents struct {
	SecuritySchemes map[string]map[string]string `json:"securitySchemes"`
	Schemas         map[string]oaSchema          `json:"schemas"`
	Responses       map[string]oaResponse        `json:"responses"`
}

const oaDescription = `Every route this server mounts.

Generated from the router, so it is complete. The common request bodies are
described; response bodies and query parameters are not. Scoped API tokens need the access in
x-kuso-scoped-token and, on a route with {project}, that project; "refused"
routes need an unscoped token. A caller's role is checked on top of that: a
project editor may make a change where x-kuso-editor says, and only then what
the handler allows (docs/ROLES.md).
Operations with an empty security list need no session: they are public, or
carry their own credential in the path, body or header.`

// openAPISpec builds the document. authed holds the "METHOD pattern" keys
// mounted in the authenticated group.
func openAPISpec(routes chi.Routes, authed map[string]bool) (*oaDoc, error) {
	doc := &oaDoc{
		OpenAPI:  "3.0.3",
		Info:     oaInfo{Title: "kuso API", Version: version.Version(), Description: oaDescription},
		Servers:  []oaServer{{URL: "/"}},
		Security: []map[string][]string{{"bearer": {}}},
		Paths:    map[string]map[string]oaOperation{},
		Components: oaComponents{
			SecuritySchemes: map[string]map[string]string{
				"bearer": {"type": "http", "scheme": "bearer", "description": "Session or API token (kuso token create)."},
			},
			Schemas: map[string]oaSchema{"Error": {
				Type: "object", Required: []string{"error"},
				Properties: map[string]oaSchema{"error": {Type: "string"}, "code": {Type: "string"}, "requestId": {Type: "string"}},
			}},
			Responses: map[string]oaResponse{"Error": {
				Description: "Error envelope",
				Content:     map[string]oaMedia{"application/json": {Schema: oaSchema{Ref: "#/components/schemas/Error"}}},
			}},
		},
	}
	scoped := auth.ScopedRoutes()
	// Templated paths that differ only in parameter names are one path.
	byShape := map[string]string{}
	err := chi.Walk(routes, func(method, pattern string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodConnect {
			return nil // not an OpenAPI method; only the any-method webui proxy has it
		}
		path, params := oaPath(pattern)
		shape := oaParam.ReplaceAllString(path, "{}")
		if first, ok := byShape[shape]; ok {
			path = first
			_, params = oaPath(first)
		}
		byShape[shape] = path

		op := oaOperation{
			OperationID: oaOperationID(method, path),
			Summary:     oaSummary(method, pattern, h),
			Tags:        []string{oaTag(path)},
			Responses:   map[string]oaResponse{"default": {Ref: "#/components/responses/Error"}},
			WebSocket:   strings.HasPrefix(path, "/ws/"),
		}
		for _, p := range params {
			op.Parameters = append(op.Parameters, oaParameter{Name: p, In: "path", Required: true, Schema: oaSchema{Type: "string"}})
		}
		switch {
		case op.WebSocket:
			op.Responses["101"] = oaResponse{Description: "Switching to WebSocket"}
		default:
			success := oaResponse{Description: "Success"}
			if t := oaResponses[method+" "+pattern]; t != nil {
				success.Content = map[string]oaMedia{"application/json": {Schema: oaTypeSchema(t, 0)}}
			}
			op.Responses["2XX"] = success
		}
		body := oaBodies[method+" "+pattern]
		if body != nil || slices.Contains([]string{http.MethodPost, http.MethodPut, http.MethodPatch}, method) {
			media := oaMedia{}
			if body != nil {
				media.Schema = oaTypeSchema(body, 0)
			}
			op.RequestBody = &oaBody{Content: map[string]oaMedia{"application/json": media}}
		}
		key := method + " " + pattern
		op.Clients = clientCoverage[key]
		if q := oaDryRun[key]; q != "" {
			op.DryRun = q
			op.Parameters = append(op.Parameters, oaParameter{Name: strings.SplitN(q, "=", 2)[0], In: "query", Schema: oaSchema{Type: "string"}})
		}
		switch access, ok := scoped[key]; {
		case ok:
			op.ScopedToken = string(access)
		case !authed[key] && !ownSessionCheck(pattern):
			op.Security = &[]map[string][]string{}
		default:
			op.ScopedToken = "refused"
		}
		if method != http.MethodGet && strings.HasPrefix(pattern, "/api/projects/{project}") {
			op.Editor = httphandlers.EditorMay(key)
		}
		if doc.Paths[path] == nil {
			doc.Paths[path] = map[string]oaOperation{}
		}
		doc.Paths[path][strings.ToLower(method)] = op
		return nil
	})
	return doc, err
}

// ownSessionCheck is a route mounted outside the authenticated group that
// still verifies a session itself.
func ownSessionCheck(pattern string) bool {
	return strings.HasPrefix(pattern, "/ws/") || pattern == "/metrics" || pattern == "/api/metrics/export"
}

var oaParam = regexp.MustCompile(`\{([^}:]+)(?::[^}]*)?\}`)

// oaPath spells a chi pattern the OpenAPI way, without parameter regexes
// and with a catch-all as {path}, and returns the parameter names.
func oaPath(pattern string) (string, []string) {
	if p, ok := strings.CutSuffix(pattern, "/*"); ok {
		pattern = p + "/{path}"
	}
	var names []string
	for _, m := range oaParam.FindAllStringSubmatch(pattern, -1) {
		names = append(names, m[1])
	}
	return oaParam.ReplaceAllString(pattern, "{$1}"), names
}

// oaOperationID is stable and unique: the method and the path spelled out.
func oaOperationID(method, path string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	for _, seg := range strings.FieldsFunc(strings.TrimPrefix(path, "/api"), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '{'
	}) {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			b.WriteString("By")
			seg = name
		}
		b.WriteString(strings.ToUpper(seg[:1]) + seg[1:])
	}
	return b.String()
}

// oaTag groups by the resource: the segment after the project, else after /api.
func oaTag(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) > 1 && (segs[0] == "api" || segs[0] == "ws") {
		segs = segs[1:]
	}
	if len(segs) > 2 && segs[0] == "projects" {
		if !strings.HasPrefix(segs[2], "{") {
			return segs[2]
		}
	}
	return segs[0]
}

var oaHandlerName = regexp.MustCompile(`\.([A-Z][A-Za-z0-9]*)(?:-fm)?$`)

// oaSummary is the handler's name in words, or the route for a closure.
func oaSummary(method, pattern string, h http.Handler) string {
	if v := reflect.ValueOf(h); v.Kind() == reflect.Func {
		if fn := runtime.FuncForPC(v.Pointer()); fn != nil {
			if m := oaHandlerName.FindStringSubmatch(fn.Name()); m != nil {
				words := splitCamel(m[1])
				if noun := lastNoun(pattern, words); !strings.Contains(words, " ") && noun != "" { // "List" of a BuildsHandler
					words += " " + noun
				}
				return words
			}
		}
	}
	return method + " " + pattern
}

// lastNoun is the last segment of the pattern that isn't a parameter or
// the verb itself, so Undo on /sessions/{session}/undo reads "Undo
// sessions", not "Undo undo".
func lastNoun(pattern, verb string) string {
	segs := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(segs) > 1 && (segs[0] == "api" || segs[0] == "ws") {
		segs = segs[1:]
	}
	for _, s := range slices.Backward(segs) {
		if !strings.HasPrefix(s, "{") && s != "*" && !strings.EqualFold(s, verb) {
			return s
		}
	}
	return ""
}

// splitCamel turns "GetEnvDomains" into "Get env domains".
func splitCamel(s string) string {
	var words []string
	start := 0
	rs := []rune(s)
	for i := 1; i < len(rs); i++ {
		if unicode.IsUpper(rs[i]) && (!unicode.IsUpper(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
			words = append(words, string(rs[start:i]))
			start = i
		}
	}
	words = append(words, string(rs[start:]))
	for i, w := range words {
		if i > 0 && w != strings.ToUpper(w) {
			words[i] = strings.ToLower(w)
		}
	}
	return strings.Join(words, " ")
}

// routeKeys is the "METHOD pattern" set mounted so far.
func routeKeys(routes chi.Routes) map[string]bool {
	out := map[string]bool{}
	_ = chi.Walk(routes, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		out[method+" "+pattern] = true
		return nil
	})
	return out
}

// openAPI serves the document, built on the first request because routes
// are still being mounted when the handler is.
type openAPI struct {
	routes chi.Routes
	authed map[string]bool

	once sync.Once
	body []byte
	err  error
}

func (o *openAPI) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	o.once.Do(func() {
		var doc *oaDoc
		if doc, o.err = openAPISpec(o.routes, o.authed); o.err == nil {
			o.body, o.err = json.Marshal(doc)
		}
	})
	if o.err != nil {
		httperr.Write(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(o.body)
}

// mounted records what mount adds to the router as authenticated routes.
func (o *openAPI) mounted(mount func()) {
	before := routeKeys(o.routes)
	mount()
	o.authed = routeKeys(o.routes)
	for k := range before {
		delete(o.authed, k)
	}
}
