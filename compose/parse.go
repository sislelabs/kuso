// Package compose converts a docker-compose.yml into kuso's
// config-as-code shape (the kuso.yaml that POST
// /api/projects/{p}/apply consumes). The conversion is a pure
// function from compose bytes to a kuso.yaml document plus a Report
// of every mapping decision and every compose key that has no kuso
// equivalent — flagged, never silently dropped.
//
// Layout (mirrors the coolify importer module):
//   - parse.go    — load + parse docker-compose.yml via compose-go
//   - convert.go  — compose model → kuso.yaml (Doc) + Report
//   - classify.go — datastore-image detection → addon kind + version
//   - report.go   — Report type + rendering
//   - mapping.go  — small shared helpers (slugify, port parse, tag→version)
//
// The module deliberately carries its own kuso.yaml struct (Doc /
// Service / Addon) rather than importing server-go's internal spec
// package — internal/ is not importable across modules, and keeping a
// local mirror is exactly how the coolify importer stays decoupled.
// The authoritative validation still happens server-side when the
// generated YAML is fed back through spec.Parse on apply.
package compose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"gopkg.in/yaml.v3"
)

// Parse loads and resolves a docker-compose file from raw bytes.
// workingDir anchors relative env_file / build-context paths; pass the
// directory the compose file lives in (or "" when those don't need to
// resolve, e.g. an uploaded file with no sibling env_files).
//
// ${VAR} never reads the importer's shell environment. Defaults the
// file carries (${VAR:-def}) resolve before the model is loaded, so
// they work in ports and volumes too; unresolved variables and "$$"
// stay verbatim for the converter to flag and unescape.
func Parse(ctx context.Context, raw []byte, workingDir string) (*types.Project, error) {
	return parse(ctx, raw, workingDir, false)
}

// ParseUploaded parses a compose file received over the network (the
// server's /api/import/compose). Unlike Parse it must never touch the
// local filesystem: `include:` and `extends: {file: …}` are refused
// outright, and the loader runs against an empty temp dir so nothing
// relative resolves to a real file either.
func ParseUploaded(ctx context.Context, raw []byte) (*types.Project, error) {
	if err := checkUpload(raw); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "kuso-compose-")
	if err != nil {
		return nil, fmt.Errorf("parse compose: %w", err)
	}
	defer os.RemoveAll(dir)
	return parse(ctx, raw, dir, true)
}

// checkUpload refuses a file too large to convert, and the compose keys that make the loader
// read other files (env_file is never read: SkipResolveEnvironment). Decoding through yaml.v3 resolves anchors and merge
// keys, so an aliased `extends` mapping is caught too. Every document is
// checked: the loader merges all of them.
func checkUpload(raw []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []map[string]any
	for {
		var doc any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			return checkUploadSize(docs)
		} else if err != nil {
			return fmt.Errorf("parse compose: %w", err)
		}
		top := stringKeys(doc)
		if err := rejectFileReferencesDoc(top); err != nil {
			return err
		}
		docs = append(docs, top)
	}
}

// stringKeys returns v as a map keyed the way the loader reads it: a
// mapping with a tagged or non-string key decodes as map[any]any, which a
// map[string]any assertion would skip.
func stringKeys(v any) map[string]any {
	out := map[string]any{}
	switch m := v.(type) {
	case map[string]any:
		for k, e := range m {
			out[k] = e
		}
	case map[any]any:
		for k, e := range m {
			out[fmt.Sprint(k)] = e
		}
	}
	return out
}

func rejectFileReferencesDoc(doc map[string]any) error {
	if _, ok := doc["include"]; ok {
		return fmt.Errorf("parse compose: `include:` is not supported for uploaded compose files — inline the included services")
	}
	// Jobs take the same file references as services, and kuso imports none.
	if _, ok := doc["jobs"]; ok {
		return fmt.Errorf("parse compose: `jobs:` is not supported for uploaded compose files — remove it and add the jobs as kuso crons or runs")
	}
	services := stringKeys(doc["services"])
	for name, s := range services {
		svc := stringKeys(s)
		if _, ok := svc["label_file"]; ok {
			return fmt.Errorf("parse compose: service %q: `label_file` is not supported for uploaded compose files — inline the labels", name)
		}
		// A hook can name a label_file, and each one is a copy of its whole
		// service, which checkUploadSize doesn't count. kuso imports none.
		if _, ok := svc["pre_start"]; ok {
			return fmt.Errorf("parse compose: service %q: `pre_start` is not supported for uploaded compose files — use a release hook, or fold it into the entrypoint", name)
		}
		if _, ok := stringKeys(svc["extends"])["file"]; ok {
			return fmt.Errorf("parse compose: service %q: `extends.file` is not supported for uploaded compose files — inline the base service", name)
		}
	}
	return nil
}

// noFiles refuses every file the loader asks for, in case a new compose key
// names one that rejectFileReferencesDoc doesn't know.
type noFiles struct{}

func (noFiles) Accept(string) bool { return true }
func (noFiles) Load(context.Context, string) (string, error) {
	return "", errors.New("other files are not supported for uploaded compose files")
}
func (noFiles) Dir(string) string { return "" }

func parse(ctx context.Context, raw []byte, workingDir string, uploaded bool) (*types.Project, error) {
	if workingDir == "" {
		workingDir = "."
	}
	abs, err := filepath.Abs(workingDir)
	if err != nil {
		abs = workingDir
	}
	cfg := types.ConfigDetails{
		WorkingDir: abs,
		ConfigFiles: []types.ConfigFile{
			{Filename: filepath.Join(abs, "docker-compose.yml"), Content: raw},
		},
	}
	proj, err := loader.LoadWithContext(ctx, cfg, func(o *loader.Options) {
		o.SkipInterpolation = false
		o.Interpolate.LookupValue = func(string) (string, bool) { return "", false }
		o.Interpolate.Substitute = func(v string, _ template.Mapping) (string, error) { return resolveDefaults(v), nil }
		o.SkipValidation = false
		o.SkipNormalization = false
		o.ResolvePaths = false
		o.SkipConsistencyCheck = true
		o.SkipInclude = uploaded
		o.SkipResolveLabels = uploaded
		if uploaded {
			o.ResourceLoaders = []loader.ResourceLoader{noFiles{}}
		}
		// Don't read env_file contents off disk: an import shouldn't
		// fail just because a referenced .env isn't present next to the
		// compose file (and we don't inline those values anyway — we
		// flag them). The EnvFiles field is still populated so the
		// converter can report them.
		o.SkipResolveEnvironment = true
		o.SetProjectName("import", false)
	})
	if err != nil {
		return nil, fmt.Errorf("parse compose: %w", err)
	}
	return proj, nil
}
