package handlers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// A kube CR struct decoded straight from a request body lets the client set
// every field of it, including the ones only kuso writes: a cron's image
// carried a digest that way (ISO-01). Each entry says why decoding that
// struct whole is fine; anything else needs a request type of its own.
var decodableKubeTypes = map[string]string{
	"KusoPlacement":       "labels and nodes only; must match a live node",
	"KusoSecurityContext": "ValidateSecurityContext allowlists the capabilities",
	"KusoHealthcheck":     "normalizeHealthcheck checks every field",
	"KusoFile":            "NormalizeFiles checks every field; it names a key, never a Secret",
	"KusoCronOnFailure":   "webhook URL plus a secretRef that validateOnFailureSecretRef checks",
	"KusoSecretKeyRef":    "validateOnFailureSecretRef checks the owner",
	"KusoAddonExternal":   "filled by the handler from api/apiv1 types",
	"KusoAddonPooler":     "filled by the handler from api/apiv1 types; validatePooler",
}

func TestRequestTypesEmbedOnlyReviewedKubeStructs(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(path, string(filepath.Separator)+"kube"+string(filepath.Separator)) {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.TypeSpec:
					st, ok := x.Type.(*ast.StructType)
					if ok && isRequestName(x.Name.Name) {
						checkStruct(t, path, x.Name.Name, st)
					}
				case *ast.ValueSpec:
					// var body struct{…} and var body kube.X in a handler.
					if !strings.Contains(path, filepath.Join("http", "handlers")) || len(x.Names) != 1 {
						return true
					}
					name := x.Names[0].Name
					if name != "body" && name != "req" && name != "in" && name != "wire" && name != "patch" {
						return true
					}
					if st, ok := x.Type.(*ast.StructType); ok {
						checkStruct(t, path, "var "+name, st)
					} else if k := kubeType(x.Type); k != "" && decodableKubeTypes[k] == "" {
						t.Errorf("%s: var %s is a whole kube.%s", path, name, k)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func isRequestName(n string) bool {
	for _, s := range []string{"Request", "Req", "Patch", "Update", "Body", "Input"} {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return strings.HasPrefix(n, "Create") || strings.HasPrefix(n, "Update") || strings.HasPrefix(n, "Patch")
}

func checkStruct(t *testing.T, path, name string, st *ast.StructType) {
	t.Helper()
	for _, f := range st.Fields.List {
		if f.Tag == nil || !strings.Contains(f.Tag.Value, "json:") || strings.Contains(f.Tag.Value, `json:"-"`) {
			continue
		}
		if k := kubeType(f.Type); k != "" && decodableKubeTypes[k] == "" {
			field := ""
			if len(f.Names) > 0 {
				field = f.Names[0].Name
			}
			t.Errorf("%s: %s.%s decodes a whole kube.%s from a request; give it a type with only the fields a client may set", path, name, field, k)
		}
	}
}

// kubeType returns X when e is kube.X, through pointers, slices and maps.
func kubeType(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return kubeType(x.X)
	case *ast.ArrayType:
		return kubeType(x.Elt)
	case *ast.MapType:
		return kubeType(x.Value)
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == "kube" && strings.HasPrefix(x.Sel.Name, "Kuso") {
			return x.Sel.Name
		}
	}
	return ""
}
