package kubetest

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/rest"
)

// Server is an apiserver over HTTP, for measuring what a call costs: unlike
// the fakes it makes the client decode what it lists, and a selector leaves
// the rest unsent. Objects are stored as sent: no defaulting, no GC.
type Server struct {
	mu       sync.Mutex
	rv       int
	objects  map[string]map[string]*object // "/apis/g/v/plural" -> "ns/name"
	watchers map[*watcher]bool
	calls    map[string]int
	sent     int64
	before   func(verb, path string) int
}

type object struct {
	labels labels.Set
	raw    []byte
	body   map[string]any
}

type watcher struct {
	res, ns string
	events  chan []byte
}

// NewServer starts a Server and returns it with a config for its clients.
func NewServer(t testing.TB) (*Server, *rest.Config) {
	s := &Server{rv: 1000, objects: map[string]map[string]*object{}, watchers: map[*watcher]bool{}, calls: map[string]int{}}
	ts := httptest.NewServer(s)
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
	})
	return s, &rest.Config{Host: ts.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}}
}

// Before makes f see every request that isn't a watch; a status it returns
// (not 0) is the answer.
func (s *Server) Before(f func(verb, path string) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = f
}

// Calls returns the requests answered since the last call, by "verb resource".
// Watches aren't counted.
func (s *Server) Calls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.calls
	s.calls = map[string]int{}
	return out
}

// SentBytes is how much JSON answers have carried.
func (s *Server) SentBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent
}

// Names lists what is stored under resource.
func (s *Server) Names(resource string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.objects[resource]))
}

// Put stores obj under resource ("/apis/<g>/<v>/<plural>" or "/api/v1/<plural>").
func (s *Server) Put(resource string, obj map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := obj["metadata"].(map[string]any)
	s.store(resource, str(meta, "namespace"), str(meta, "name"), obj, "ADDED")
}

func (s *Server) store(resource, ns, name string, body map[string]any, event string) *object {
	s.rv++
	meta, _ := body["metadata"].(map[string]any)
	meta["resourceVersion"] = strconv.Itoa(s.rv)
	if str(meta, "uid") == "" {
		meta["uid"] = "uid-" + strconv.Itoa(s.rv)
	}
	if str(meta, "creationTimestamp") == "" {
		meta["creationTimestamp"] = "2026-01-01T00:00:00Z"
	}
	o := &object{body: body, labels: labels.Set{}}
	lbls, _ := meta["labels"].(map[string]any)
	for k, v := range lbls {
		o.labels[k], _ = v.(string)
	}
	o.raw, _ = json.Marshal(body)
	if s.objects[resource] == nil {
		s.objects[resource] = map[string]*object{}
	}
	s.objects[resource][ns+"/"+name] = o
	s.notify(resource, ns, event, o.raw)
	return o
}

func (s *Server) notify(resource, ns, event string, raw []byte) {
	for w := range s.watchers {
		if w.res == resource && (w.ns == "" || w.ns == ns) {
			w.events <- slices.Concat([]byte(`{"type":"`+event+`","object":`), raw, []byte("}\n"))
		}
	}
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }

// split takes "/apis/g/v[/namespaces/ns]/plural[/name[/sub]]" apart.
func split(path string) (resource, ns, name, sub string) {
	p := strings.Split(strings.Trim(path, "/"), "/")
	n := 3
	if p[0] == "api" {
		n = 2
	}
	if len(p) <= n {
		return path, "", "", ""
	}
	root, p := "/"+strings.Join(p[:n], "/"), p[n:]
	if p[0] == "namespaces" && len(p) > 2 {
		ns, p = p[1], p[2:]
	}
	at := func(i int) string {
		if i < len(p) {
			return p[i]
		}
		return ""
	}
	return root + "/" + p[0], ns, at(1), at(2)
}

func status(w http.ResponseWriter, code int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"`+reason+`","message":"`+reason+`","code":`+strconv.Itoa(code)+`}`)
}

// typeMatches understands the one field selector the server uses, a Secret's
// "type=x" or "type!=x".
func typeMatches(sel string, body map[string]any) bool {
	if want, ok := strings.CutPrefix(sel, "type!="); ok {
		return str(body, "type") != want
	}
	want, ok := strings.CutPrefix(sel, "type=")
	return !ok || str(body, "type") == want
}

func mergePatch(dst, patch map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range patch {
		switch v := v.(type) {
		case nil:
			delete(dst, k)
		case map[string]any:
			cur, _ := dst[k].(map[string]any)
			dst[k] = mergePatch(cur, v)
		default:
			dst[k] = v
		}
	}
	return dst
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resource, ns, name, _ := split(r.URL.Path)
	q := r.URL.Query()
	if q.Get("watch") != "" {
		s.watch(w, r, resource, ns, q)
		return
	}
	verb := map[string]string{"GET": "get", "POST": "create", "PUT": "update", "PATCH": "patch", "DELETE": "delete"}[r.Method]
	if verb == "get" && name == "" {
		verb = "list"
	}
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	before := s.before
	s.mu.Unlock()
	if before != nil {
		if code := before(verb, r.URL.Path); code > 0 {
			status(w, code, "InternalError")
			return
		}
	}
	code, reason, parts := s.answer(verb, resource, ns, name, q, body)
	if reason != "" {
		status(w, code, reason)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	for _, p := range parts {
		_, _ = w.Write(p)
	}
}

func (s *Server) answer(verb, resource, ns, name string, q url.Values, body []byte) (code int, reason string, parts [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[verb+" "+resource[strings.LastIndex(resource, "/")+1:]]++
	defer func() {
		for _, p := range parts {
			s.sent += int64(len(p))
		}
	}()
	if verb == "list" {
		sel, err := labels.Parse(q.Get("labelSelector"))
		if err != nil {
			return 400, "BadRequest", nil
		}
		parts = append(parts, nil)
		limit, _ := strconv.Atoi(q.Get("limit"))
		objs, next := s.objects[resource], ""
		for _, k := range slices.Sorted(maps.Keys(objs)) {
			o := objs[k]
			if k < q.Get("continue") || (ns != "" && !strings.HasPrefix(k, ns+"/")) || !sel.Matches(o.labels) || !typeMatches(q.Get("fieldSelector"), o.body) {
				continue
			}
			if limit > 0 && len(parts)/2 == limit {
				next = k
				break
			}
			if len(parts) > 1 {
				parts = append(parts, []byte(","))
			}
			parts = append(parts, o.raw)
		}
		parts[0] = []byte(`{"kind":"List","apiVersion":"v1","metadata":{"resourceVersion":"` + strconv.Itoa(s.rv) + `","continue":"` + next + `"},"items":[`)
		return 200, "", append(parts, []byte("]}"))
	}
	in := map[string]any{}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	inMeta, _ := in["metadata"].(map[string]any)
	if verb == "create" {
		if inMeta == nil {
			return 400, "BadRequest", nil
		}
		if name == "" {
			name = str(inMeta, "name")
		}
		if s.objects[resource][ns+"/"+name] != nil {
			return 409, "AlreadyExists", nil
		}
		inMeta["namespace"] = ns
		return 201, "", [][]byte{s.store(resource, ns, name, in, "ADDED").raw}
	}
	cur := s.objects[resource][ns+"/"+name]
	if cur == nil {
		return 404, "NotFound", nil
	}
	curMeta := cur.body["metadata"].(map[string]any)
	switch verb {
	case "get":
		return 200, "", [][]byte{cur.raw}
	case "update":
		if rv := str(inMeta, "resourceVersion"); rv != "" && rv != str(curMeta, "resourceVersion") {
			return 409, "Conflict", nil
		}
		inMeta["uid"], inMeta["namespace"] = curMeta["uid"], ns
		return 200, "", [][]byte{s.store(resource, ns, name, in, "MODIFIED").raw}
	case "patch":
		out := map[string]any{}
		_ = json.Unmarshal(cur.raw, &out)
		return 200, "", [][]byte{s.store(resource, ns, name, mergePatch(out, in), "MODIFIED").raw}
	case "delete":
		if pre, _ := in["preconditions"].(map[string]any); pre != nil {
			for _, k := range []string{"uid", "resourceVersion"} {
				if want := str(pre, k); want != "" && want != str(curMeta, k) {
					return 409, "Conflict", nil
				}
			}
		}
		delete(s.objects[resource], ns+"/"+name)
		s.notify(resource, ns, "DELETED", cur.raw)
		return 200, "", [][]byte{cur.raw}
	}
	return 405, "MethodNotAllowed", nil
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request, resource, ns string, q url.Values) {
	if q.Get("sendInitialEvents") != "" {
		status(w, 422, "Invalid") // reflectors fall back to list+watch
		return
	}
	since, _ := strconv.Atoi(q.Get("resourceVersion"))
	me := &watcher{res: resource, ns: ns, events: make(chan []byte, 100_000)}
	s.mu.Lock()
	for k, o := range s.objects[resource] {
		rv, _ := strconv.Atoi(str(o.body["metadata"].(map[string]any), "resourceVersion"))
		if rv > since && (ns == "" || strings.HasPrefix(k, ns+"/")) {
			me.events <- slices.Concat([]byte(`{"type":"ADDED","object":`), o.raw, []byte("}\n"))
		}
	}
	s.watchers[me] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.watchers, me)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	flush := w.(http.Flusher)
	flush.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-me.events:
			if _, err := w.Write(ev); err != nil {
				return
			}
			flush.Flush()
		}
	}
}
