// Package wiretypes writes the web's TypeScript types and the CLI's request
// types from the server's own Go types, and fails when either is stale.
// `make update-goldens` rewrites them.
package wiretypes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

const (
	tsFile  = "../../../web/src/types/generated.ts"
	cliFile = "../../../cli/pkg/kusoApi/requests_generated.go"
	header  = "// Code generated from the server's Go types by server-go/internal/wiretypes. DO NOT EDIT.\n" +
		"// The field docs are on those types. Rewrite with `make update-goldens`.\n"
)

var tsRoots = []reflect.Type{
	reflect.TypeFor[kube.KusoProjectSpec](),
	reflect.TypeFor[kube.KusoServiceSpec](),
	reflect.TypeFor[kube.KusoEnvironmentSpec](),
	reflect.TypeFor[kube.KusoAddonSpec](),
	reflect.TypeFor[kube.KusoCronSpec](),
	reflect.TypeFor[projects.EnvVar](),
	reflect.TypeFor[apiv1.CreateProjectRequest](),
	reflect.TypeFor[apiv1.UpdateProjectRequest](),
	reflect.TypeFor[apiv1.CreateServiceRequest](),
	reflect.TypeFor[projects.PatchServiceRequest](),
	reflect.TypeFor[projects.CreateEnvRequest](),
	reflect.TypeFor[apiv1.CreateAddonRequest](),
	reflect.TypeFor[apiv1.UpdateAddonRequest](),
	reflect.TypeFor[crons.CreateCronRequest](),
}

// cliRoots are requests that need kube types, so they can't live in
// api/apiv1 for the CLI to import.
var cliRoots = []reflect.Type{
	reflect.TypeFor[projects.PatchServiceRequest](),
	reflect.TypeFor[projects.CreateEnvRequest](),
	reflect.TypeFor[crons.CreateCronRequest](),
	reflect.TypeFor[crons.UpdateCronRequest](),
	reflect.TypeFor[crons.CreateProjectCronRequest](),
	reflect.TypeFor[crons.UpdateProjectCronRequest](),
}

// tsNames and cliNames are the types whose name is taken, or that callers
// already know by another one.
var tsNames = map[reflect.Type]string{
	reflect.TypeFor[projects.EnvVar](): "ServiceEnvVar",
}

var cliNames = map[reflect.Type]string{
	reflect.TypeFor[projects.ServiceImageSpec]():     "PatchImageRequest",
	reflect.TypeFor[projects.PatchPreviewsRequest](): "PatchServicePreviewsRequest",
	reflect.TypeFor[projects.VolumeBackupPatch]():    "VolumeBackupSettings",
	reflect.TypeFor[projects.UpdateVerifySpec]():     "VerifyPatch",
	reflect.TypeFor[kube.KusoHealthcheck]():          "Healthcheck",
	reflect.TypeFor[kube.KusoSecurityContext]():      "PatchSecurityContextRequest",
	reflect.TypeFor[kube.KusoCapabilities]():         "PatchCapabilitiesRequest",
	reflect.TypeFor[kube.KusoCronOnFailure]():        "CronOnFailure",
	reflect.TypeFor[kube.KusoSecretKeyRef]():         "CronSecretKeyRef",
	reflect.TypeFor[crons.OnFailureUpdate]():         "CronOnFailureUpdate",
	reflect.TypeFor[crons.ImageRef]():                "CronImage",
}

func TestWebTypesAreCurrent(t *testing.T) { checkGenerated(t, tsFile, typescript(t)) }

func TestCLITypesAreCurrent(t *testing.T) { checkGenerated(t, cliFile, cliGo(t)) }

func checkGenerated(t *testing.T, path string, want []byte) {
	t.Helper()
	if os.Getenv("KUSO_UPDATE_GOLDENS") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s does not match the server's types: run `make update-goldens` and commit it", strings.TrimPrefix(path, "../../../"))
	}
}

// queue hands out each struct once, in the order it was first referenced.
type queue struct {
	t     *testing.T
	types []reflect.Type
	named map[string]reflect.Type
	names map[reflect.Type]string // overrides
}

func newQueue(t *testing.T, roots []reflect.Type, names map[reflect.Type]string) *queue {
	q := &queue{t: t, named: map[string]reflect.Type{}, names: names}
	for _, r := range roots {
		q.ref(r)
	}
	return q
}

func (q *queue) ref(t reflect.Type) string {
	name := q.name(t)
	if name == "" {
		q.t.Fatalf("%s: give the struct a name", t)
	}
	if have := q.named[name]; have == nil {
		q.named[name] = t
		q.types = append(q.types, t)
	} else if have != t {
		q.t.Fatalf("%s and %s have the same name", have, t)
	}
	return name
}

func (q *queue) name(t reflect.Type) string {
	if n := q.names[t]; n != "" {
		return n
	}
	return t.Name()
}

// jsonField is how encoding/json writes f; name is "" for an embedded struct
// whose fields are its parent's.
func jsonField(f reflect.StructField) (name string, optional, skip bool) {
	name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "-" || !f.IsExported() {
		return "", false, true
	}
	if name == "" && !f.Anonymous {
		name = f.Name
	}
	return name, strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero"), false
}

func typescript(t *testing.T) []byte {
	var b strings.Builder
	b.WriteString(header)
	q := newQueue(t, tsRoots, tsNames)
	for i := 0; i < len(q.types); i++ {
		st := q.types[i]
		var parents []string
		var body strings.Builder
		for f := range st.Fields() {
			name, optional, skip := jsonField(f)
			switch {
			case skip:
				continue
			case name == "":
				parents = append(parents, tsType(q, f.Type))
				continue
			}
			ts, mark := tsType(q, f.Type), ""
			if k := f.Type.Kind(); optional {
				mark = "?"
			} else if k == reflect.Pointer || k == reflect.Slice || k == reflect.Map {
				ts += " | null"
			}
			fmt.Fprintf(&body, "  %s%s: %s;\n", name, mark, ts)
		}
		extends := ""
		if len(parents) > 0 {
			extends = " extends " + strings.Join(parents, ", ")
		}
		fmt.Fprintf(&b, "\nexport interface %s%s {\n%s}\n", q.name(st), extends, body.String())
	}
	return []byte(b.String())
}

func tsType(q *queue, t reflect.Type) string {
	switch t {
	case reflect.TypeFor[time.Time]():
		return "string"
	case reflect.TypeFor[json.RawMessage]():
		return "unknown"
	}
	switch t.Kind() {
	case reflect.Pointer:
		return tsType(q, t.Elem())
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int32, reflect.Int64:
		return "number"
	case reflect.Slice:
		return tsType(q, t.Elem()) + "[]"
	case reflect.Map:
		return "Record<string, " + tsType(q, t.Elem()) + ">"
	case reflect.Interface:
		return "unknown"
	case reflect.Struct:
		return q.ref(shared(t))
	}
	q.t.Fatalf("no TypeScript for %s", t)
	return ""
}

func cliGo(t *testing.T) []byte {
	var b strings.Builder
	b.WriteString(header + "\npackage kusoApi\n\nimport apiv1 \"github.com/sislelabs/kuso/api/apiv1\"\n")
	q := newQueue(t, cliRoots, cliNames)
	for i := 0; i < len(q.types); i++ {
		st := q.types[i]
		fmt.Fprintf(&b, "\ntype %s struct {\n", q.name(st))
		for f := range st.Fields() {
			name, _, skip := jsonField(f)
			if skip {
				continue
			}
			if name == "" {
				t.Fatalf("%s embeds %s: a CLI type can't", st, f.Type)
			}
			fmt.Fprintf(&b, "%s %s `json:%q`\n", f.Name, goType(q, f.Type), f.Tag.Get("json"))
		}
		b.WriteString("}\n")
	}
	out, err := format.Source([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func goType(q *queue, t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + goType(q, t.Elem())
	case reflect.Slice:
		return "[]" + goType(q, t.Elem())
	case reflect.Map:
		return "map[" + goType(q, t.Key()) + "]" + goType(q, t.Elem())
	case reflect.Interface:
		return "any"
	case reflect.Struct:
		if t = shared(t); t.PkgPath() == reflect.TypeFor[apiv1.ServiceDomain]().PkgPath() {
			return "apiv1." + t.Name()
		}
		return q.ref(t)
	}
	return t.String()
}

// shared swaps the server's domain type, which embeds a kube type, for the
// one clients have.
func shared(t reflect.Type) reflect.Type {
	if t == reflect.TypeFor[projects.ServiceDomain]() {
		return reflect.TypeFor[apiv1.ServiceDomain]()
	}
	return t
}

func TestServiceDomainsAreTheSameOnTheWire(t *testing.T) {
	t.Parallel()
	var fields func(t reflect.Type, out map[string]string) map[string]string
	fields = func(t reflect.Type, out map[string]string) map[string]string {
		for f := range t.Fields() {
			if name, _, _ := jsonField(f); name == "" {
				fields(f.Type, out)
			} else {
				out[name] = f.Type.String()
			}
		}
		return out
	}
	server := fields(reflect.TypeFor[projects.ServiceDomain](), map[string]string{})
	client := fields(reflect.TypeFor[apiv1.ServiceDomain](), map[string]string{})
	if !reflect.DeepEqual(server, client) {
		t.Errorf("projects.ServiceDomain has %v, apiv1.ServiceDomain has %v", server, client)
	}
}
