package http

import (
	"maps"
	"reflect"
	"strings"
	"time"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/builds"
	"kuso/server/internal/crons"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
)

// oaBodies is the request body of the routes a client builds by hand most.
// The rest stay untyped. Types only the handlers package can name come from
// handlers.OpenAPIRequests.
var oaBodies = map[string]reflect.Type{
	"POST /api/projects":                                                    reflect.TypeFor[apiv1.CreateProjectRequest](),
	"PATCH /api/projects/{project}":                                         reflect.TypeFor[apiv1.UpdateProjectRequest](),
	"POST /api/projects/{project}/services":                                 reflect.TypeFor[apiv1.CreateServiceRequest](),
	"PATCH /api/projects/{project}/services/{service}":                      reflect.TypeFor[projects.PatchServiceRequest](),
	"POST /api/projects/{project}/services/{service}/changes":               reflect.TypeFor[projects.ServiceChangesRequest](),
	"POST /api/projects/{project}/services/{service}/domains":               reflect.TypeFor[apiv1.AddDomainRequest](),
	"PUT /api/projects/{project}/services/{service}/env-vars/{name}":        reflect.TypeFor[apiv1.SetEnvVarRequest](),
	"POST /api/projects/{project}/services/{service}/envs":                  reflect.TypeFor[projects.CreateEnvRequest](),
	"POST /api/projects/{project}/services/{service}/builds":                reflect.TypeFor[builds.CreateBuildRequest](),
	"POST /api/projects/{project}/services/{service}/runs":                  reflect.TypeFor[runs.CreateRunRequest](),
	"POST /api/projects/{project}/services/{service}/crons":                 reflect.TypeFor[crons.CreateCronRequest](),
	"PATCH /api/projects/{project}/services/{service}/crons/{name}":         reflect.TypeFor[crons.UpdateCronRequest](),
	"POST /api/projects/{project}/crons":                                    reflect.TypeFor[crons.CreateProjectCronRequest](),
	"POST /api/projects/{project}/addons":                                   reflect.TypeFor[apiv1.CreateAddonRequest](),
	"PATCH /api/projects/{project}/addons/{addon}":                          reflect.TypeFor[apiv1.UpdateAddonRequest](),
	"PUT /api/projects/{project}/services/{service}/envs/{env}/password":    reflect.TypeFor[projects.SetEnvPasswordRequest](),
	"PUT /api/projects/{project}/services/{service}/envs/{env}/maintenance": reflect.TypeFor[projects.EnvMaintenance](),
	"PATCH /api/projects/{project}/services/{service}/envs/{env}/overrides": reflect.TypeFor[projects.PatchEnvOverridesRequest](),
	"POST /api/projects/{project}/env-groups":                               reflect.TypeFor[projects.CreateEnvGroupRequest](),
	"POST /api/projects/{project}/sandboxes":                                reflect.TypeFor[runs.SandboxRequest](),
	"POST /api/projects/{project}/sandboxes/{sandbox}/exec":                 reflect.TypeFor[httphandlers.SandboxExecRequest](),
	"POST /api/projects/{project}/sandboxes/{sandbox}/extend":               reflect.TypeFor[httphandlers.SandboxExtendRequest](),
	"POST /api/projects/{project}/services/{service}/exec":                  reflect.TypeFor[httphandlers.ServiceExecRequest](),
}

func init() { maps.Copy(oaBodies, httphandlers.OpenAPIRequests()) }

// oaResponses is the success body of the routes a client decodes most.
var oaResponses = httphandlers.OpenAPIResponses()

const oaMaxDepth = 4

// oaTypeSchema describes a Go type the way encoding/json writes it.
func oaTypeSchema(t reflect.Type, depth int) oaSchema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return oaSchema{Type: "string"}
	case reflect.Bool:
		return oaSchema{Type: "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return oaSchema{Type: "integer"}
	case reflect.Float32, reflect.Float64:
		return oaSchema{Type: "number"}
	case reflect.Slice, reflect.Array:
		out := oaSchema{Type: "array"}
		if depth < oaMaxDepth {
			item := oaTypeSchema(t.Elem(), depth+1)
			out.Items = &item
		}
		return out
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return oaSchema{Type: "string"}
		}
		out := oaSchema{Type: "object"}
		if depth < oaMaxDepth {
			out.Properties = map[string]oaSchema{}
			oaStructFields(t, depth, out.Properties)
		}
		return out
	case reflect.Map:
		return oaSchema{Type: "object"}
	}
	return oaSchema{}
}

func oaStructFields(t reflect.Type, depth int, out map[string]oaSchema) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			oaStructFields(ft, depth, out)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = oaTypeSchema(f.Type, depth+1)
	}
}
