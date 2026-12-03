package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/auth"
)

// The served document has exactly the mounted routes, agrees with the scope
// table and the public list, and is a valid OpenAPI 3 path table.
func TestOpenAPI_CoversEveryRoute(t *testing.T) {
	r, iss := fullRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
	tok, err := iss.Sign(auth.Claims{
		UserID: "admin", Permissions: []string{"settings:admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	w = call(r, tok, http.MethodGet, "/api/openapi.json", "")
	var doc oaDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != http.StatusOK {
		t.Fatalf("admin: %d %v", w.Code, err)
	}

	mounted := map[string]bool{}
	for _, rt := range walkRoutes(t, r) {
		mounted[rt.String()] = true
	}
	for key := range oaBodies {
		if !mounted[key] {
			t.Errorf("oaBodies types %s, which is not a route", key)
		}
	}
	for key := range oaResponses {
		if !mounted[key] {
			t.Errorf("oaResponses types %s, which is not a route", key)
		}
	}
	for key := range oaDryRun {
		if !mounted[key] {
			t.Errorf("oaDryRun marks %s, which is not a route", key)
		}
	}
	if got := doc.Paths["/api/projects/{project}/addons/{addon}"]["patch"].DryRun; got != "dryRun=true" {
		t.Errorf("PATCH addon x-kuso-dry-run = %q", got)
	}
	if len(oaBodies) < 40 {
		t.Errorf("only %d request bodies are typed", len(oaBodies))
	}
	for key, typ := range oaBodies {
		if typ.Kind() == reflect.Struct && len(oaTypeSchema(typ, 0).Properties) == 0 {
			t.Errorf("%s: the body schema is empty", key)
		}
	}
	if got := doc.Paths["/api/projects/{project}/services/{service}/envs/{env}/resolved"]["get"].Responses["2XX"].Content["application/json"].Schema; got.Properties["withheld"].Type != "array" {
		t.Errorf("GET resolved answer = %+v", got)
	}
	patch := doc.Paths["/api/projects/{project}/services/{service}"]["patch"].RequestBody.Content["application/json"].Schema
	if patch.Properties["port"].Type != "integer" || patch.Properties["volumes"].Items == nil || patch.Properties["volumes"].Items.Properties["mountPath"].Type != "string" {
		t.Errorf("PATCH service body = %+v", patch.Properties["volumes"])
	}

	scoped := auth.ScopedRoutes()
	ids := map[string]string{}
	shapes := map[string]string{}
	var public []string
	n := 0
	for _, rt := range walkRoutes(t, r) {
		if rt.method == http.MethodConnect {
			continue
		}
		n++
		key := rt.String()
		path, _ := oaPath(rt.pattern)
		item, ok := doc.Paths[path]
		if !ok {
			// Same shape under another parameter name.
			for p := range doc.Paths {
				if oaParam.ReplaceAllString(p, "{}") == oaParam.ReplaceAllString(path, "{}") {
					item, path = doc.Paths[p], p
				}
			}
		}
		op, ok := item[strings.ToLower(rt.method)]
		if !ok {
			t.Errorf("%s is not in the spec", key)
			continue
		}
		if prev := ids[op.OperationID]; prev != "" {
			t.Errorf("operationId %s: %s and %s", op.OperationID, prev, key)
		}
		ids[op.OperationID] = key
		shape := oaParam.ReplaceAllString(path, "{}")
		if prev := shapes[shape]; prev != "" && prev != path {
			t.Errorf("%s and %s are the same path to OpenAPI", prev, path)
		}
		shapes[shape] = path
		var declared []string
		for _, p := range op.Parameters {
			if p.In == "path" {
				declared = append(declared, p.Name)
			}
		}
		if _, names := oaPath(path); !slices.Equal(declared, names) {
			t.Errorf("%s: parameters %v, path has %v", key, declared, names)
		}
		if op.Summary == "" || len(op.Tags) != 1 || op.Tags[0] == "" || len(op.Responses) != 2 {
			t.Errorf("%s: incomplete operation %+v", key, op)
		}
		words := strings.Fields(strings.ToLower(op.Summary))
		if len(words) > 0 && (words[len(words)-1] == "api" || words[len(words)-1] == "ws") {
			t.Errorf("%s: summary %q names the prefix", key, op.Summary)
		}
		for i := 1; i < len(words); i++ {
			if words[i] == words[i-1] {
				t.Errorf("%s: summary %q repeats %q", key, op.Summary, words[i])
			}
		}
		isPublic := op.Security != nil && len(*op.Security) == 0
		if isPublic {
			public = append(public, key)
		}
		switch need, ok := scoped[key]; {
		case ok && (op.ScopedToken != string(need) || isPublic):
			t.Errorf("%s: scoped token %q, want %q", key, op.ScopedToken, need)
		case !ok && !isPublic && op.ScopedToken != "refused":
			t.Errorf("%s: scoped token %q, want refused", key, op.ScopedToken)
		}
	}
	total := 0
	for _, item := range doc.Paths {
		total += len(item)
	}
	if total != n {
		t.Errorf("spec has %d operations, the router %d", total, n)
	}
	slices.Sort(public)
	if !slices.Equal(public, publicRoutes) {
		t.Errorf("public operations:\n got %s\nwant %s", strings.Join(public, "\n     "), strings.Join(publicRoutes, "\n     "))
	}
	for id, want := range map[string]string{
		"getProjectsByProjectServicesByServiceEnvsByEnvResolved": "Get resolved env",
	} {
		key := ids[id]
		_, pattern, _ := strings.Cut(key, " ")
		if op := doc.Paths[pattern]["get"]; op.Summary != want || op.Tags[0] != "services" || op.ScopedToken != "full" {
			t.Errorf("%s: %+v", id, op)
		}
	}
	if op := doc.Paths["/api/sessions/{session}/undo"]["post"]; op.Summary != "Undo sessions" {
		t.Errorf("undo summary %q", op.Summary)
	}
}
