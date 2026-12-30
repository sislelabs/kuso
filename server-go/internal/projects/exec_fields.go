package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"kuso/server/internal/kube"
)

// Execution-bearing service fields (SEC-1). Each one picks code that runs
// with the service's env (its secret, addon conns, shared secrets): the
// run command, the image, the release hook, the source repo, branch, path
// and Dockerfile, and the build-time command, builder images and build
// args (NIXPACKS_*_CMD among them) that run with the build env. Setting one is therefore the same capability as reading
// secret values, and handlers gate it on the project admin role.
//
// Clearing a field counts too when its default is other code (the project's
// branch, the image's own command): the gate compares what runs.
const (
	ExecFieldRuntime          = "runtime"
	ExecFieldImage            = "image"
	ExecFieldCommand          = "command"
	ExecFieldRelease          = "release"
	ExecFieldFromService      = "fromService"
	ExecFieldBuildCmd         = "static.buildCmd"
	ExecFieldStaticBuilder    = "static.builderImage"
	ExecFieldStaticRuntime    = "static.runtimeImage"
	ExecFieldBuildpackBuilder = "buildpacks.builderImage"
	ExecFieldBuildpackLife    = "buildpacks.lifecycleImage"
	ExecFieldBuildArgs        = "buildArgs"
	ExecFieldRepo             = "repo"
	ExecFieldRepoBranch       = "repo.branch"
	ExecFieldRepoPath         = "repo.path"
	ExecFieldSubmodules       = "repo.privateSubmodules"
	ExecFieldDockerfile       = "dockerfile"
	// A mounted file can be code or the configuration that picks it, and a
	// secretKey puts a secret where the app may serve it.
	ExecFieldFiles = "files"
	// Publishing a variable that may hold a credential reads it.
	ExecFieldPublicEnv = "publicEnv"
	// A command run in every preview.
	ExecFieldPreviewSeed = "previews.seed"
)

// ExecPatchFields returns the execution-bearing fields req would actually
// change on cur. It compares what runs before with what would run after,
// so leaving a field out or sending it empty counts exactly when that
// falls back to other code: an empty repo branch means the project's
// default branch. Values equal to what's stored (a declarative re-send, a
// masked build arg, a redacted command) don't count, so a kuso.yaml re-apply or a settings
// save that leaves them alone isn't gated. projRepo is the project's
// default repo.
func ExecPatchFields(cur *kube.KusoServiceSpec, projRepo *kube.KusoRepoRef, req PatchServiceRequest) []string {
	if cur == nil {
		cur = &kube.KusoServiceSpec{}
	}
	// An unknown mask counts as a change; the write refuses it.
	if kept, err := req.WithKeptCommands(cur); err == nil {
		req = kept
	}
	var out []string
	differs := func(field, want, have string) {
		if strings.TrimSpace(want) != strings.TrimSpace(have) {
			out = append(out, field)
		}
	}
	if req.Runtime != nil {
		differs(ExecFieldRuntime, normRuntime(*req.Runtime), normRuntime(cur.Runtime))
	}
	if req.Repo != nil {
		// PatchService drops the whole repo when the URL is empty.
		var next *kube.KusoRepoRef
		if req.Repo.URL != "" {
			next = &kube.KusoRepoRef{URL: req.Repo.URL, DefaultBranch: req.Repo.Branch, Path: req.Repo.Path}
		}
		was, will := effectiveSource(cur.Repo, projRepo), effectiveSource(next, projRepo)
		if was.URL != will.URL {
			out = append(out, ExecFieldRepo)
		}
		if was.DefaultBranch != will.DefaultBranch {
			out = append(out, ExecFieldRepoBranch)
		}
		if was.Path != will.Path {
			out = append(out, ExecFieldRepoPath)
		}
	}
	if req.PrivateSubmodules != nil {
		var have []string
		if cur.Repo != nil {
			have = cur.Repo.PrivateSubmodules
		}
		var source *kube.KusoRepoRef
		if req.Repo == nil {
			source = cur.Repo
		} else if req.Repo.URL != "" {
			source = &kube.KusoRepoRef{URL: req.Repo.URL}
		}
		var want []string
		var err error
		if len(*req.PrivateSubmodules) > 0 && source != nil {
			want, err = kube.SubmoduleRepos(source.URL, *req.PrivateSubmodules)
		}
		if err != nil || !slices.Equal(want, have) {
			out = append(out, ExecFieldSubmodules)
		}
	}
	if req.Dockerfile != nil {
		differs(ExecFieldDockerfile, normDockerfile(*req.Dockerfile), normDockerfile(cur.Dockerfile))
	}
	if req.Image != nil {
		var repo, tag string
		if cur.Image != nil {
			repo, tag = cur.Image.Repository, cur.Image.Tag
		}
		differs(ExecFieldImage, imageRef(req.Image.Repository, req.Image.Tag), imageRef(repo, tag))
	}
	if req.Command != nil && !slices.Equal(*req.Command, cur.Command) {
		out = append(out, ExecFieldCommand)
	}
	// Removing the hook runs nothing.
	if req.Release != nil && !req.Release.Clear && len(req.Release.Command) > 0 {
		var curCmd []string
		if cur.Release != nil {
			curCmd = cur.Release.Command
		}
		if !slices.Equal(req.Release.Command, curCmd) {
			out = append(out, ExecFieldRelease)
		}
	}
	if req.Static != nil {
		var c kube.KusoStaticSpec
		if cur.Static != nil {
			c = *cur.Static
		}
		differs(ExecFieldBuildCmd, req.Static.BuildCmd, c.BuildCmd)
		differs(ExecFieldStaticBuilder, req.Static.BuilderImage, c.BuilderImage)
		differs(ExecFieldStaticRuntime, req.Static.RuntimeImage, c.RuntimeImage)
	}
	if req.Buildpacks != nil {
		var c kube.KusoBuildpacksSpec
		if cur.Buildpacks != nil {
			c = *cur.Buildpacks
		}
		differs(ExecFieldBuildpackBuilder, req.Buildpacks.BuilderImage, c.BuilderImage)
		differs(ExecFieldBuildpackLife, req.Buildpacks.LifecycleImage, c.LifecycleImage)
	}
	if req.BuildArgs != nil && BuildArgsChanged(cur.BuildArgs, *req.BuildArgs) {
		out = append(out, ExecFieldBuildArgs)
	}
	if req.Files != nil {
		files, err := unmaskFiles(*req.Files, cur.Files)
		if norm, nerr := NormalizeFiles(files); err != nil || nerr != nil || !slices.Equal(norm, cur.Files) {
			out = append(out, ExecFieldFiles)
		}
	}
	if req.PublicEnv != nil && publishesSecret(cur.EnvVars, cur.PublicEnv, *req.PublicEnv) {
		out = append(out, ExecFieldPublicEnv)
	}
	if req.Previews != nil && req.Previews.Seed != nil && strings.TrimSpace(*req.Previews.Seed) != "" {
		var seed string
		if cur.Previews != nil {
			seed = cur.Previews.Seed
		}
		differs(ExecFieldPreviewSeed, *req.Previews.Seed, seed)
	}
	return out
}

// publishesSecret reports whether a name next adds to cur could publish a
// secret. An addon's, shared or managed Secret key is in none of the env
// lists, and a literal of the same name can be unset afterwards to uncover
// it, so only a name that says it is public passes.
func publishesSecret(vars []kube.KusoEnvVar, cur, next []string) bool {
	for _, name := range next {
		if slices.Contains(cur, name) {
			continue
		}
		if !isPublicEnvName(name, nil) {
			return true
		}
		for _, e := range vars {
			if e.Name == name && refersToCredential(e.Value, e.ValueFrom, nil) {
				return true
			}
		}
	}
	return false
}

// effectiveSource is what a build of a service with this repo clones, with
// the fallbacks builds.create applies, normalized for comparison.
func effectiveSource(repo, projRepo *kube.KusoRepoRef) kube.KusoRepoRef {
	r, p := coalesce(repo), coalesce(projRepo)
	if r.URL == "" {
		r.URL = p.URL
	}
	if r.DefaultBranch == "" {
		r.DefaultBranch = branchOrMain(p.DefaultBranch)
	}
	return kube.KusoRepoRef{URL: kube.RepoIdentity(r.URL), DefaultBranch: r.DefaultBranch, Path: normRepoPath(r.Path)}
}

// BuildArgsChanged reports whether next sets other build args than cur. A
// masked value keeps the stored one.
func BuildArgsChanged(cur, next map[string]string) bool {
	if len(cur) != len(next) {
		return true
	}
	for k, v := range next {
		old, ok := cur[k]
		if !ok || (v != EnvMaskSentinel && v != old) {
			return true
		}
	}
	return false
}

func imageRef(repo, tag string) string {
	if repo = strings.TrimSpace(repo); repo == "" {
		return ""
	}
	if tag = strings.TrimSpace(tag); tag == "" {
		tag = "latest"
	}
	return repo + ":" + tag
}

func normDockerfile(d string) string {
	if d = strings.TrimPrefix(strings.TrimSpace(d), "./"); d == "" {
		return "Dockerfile"
	}
	return d
}

// ExecCreateFields returns the execution-bearing fields a new service
// would be created with. projRepo is the project's default repo: a
// service on that repo, at its default branch and root path, with the
// default Dockerfile, returns none. Anything else picks other code to run
// with the project's addon conns and shared secrets, like the same change
// on PATCH does (SEC-2).
func ExecCreateFields(req CreateServiceRequest, projRepo *kube.KusoRepoRef, isService IsServiceFunc) []string {
	var out []string
	if req.Repo != nil {
		var p kube.KusoRepoRef
		if projRepo != nil {
			p = *projRepo
		}
		if u := strings.TrimSpace(req.Repo.URL); u != "" && kube.RepoIdentity(u) != kube.RepoIdentity(p.URL) {
			out = append(out, ExecFieldRepo)
		}
		projBranch := p.DefaultBranch
		if projBranch == "" {
			projBranch = "main" // what builds fall back to
		}
		out = appendIfSet(out, ExecFieldRepoBranch, req.Repo.DefaultBranch, projBranch)
		if rp := normRepoPath(req.Repo.Path); rp != "" && rp != normRepoPath(p.Path) {
			out = append(out, ExecFieldRepoPath)
		}
	}
	if normDockerfile(req.Dockerfile) != "Dockerfile" {
		out = append(out, ExecFieldDockerfile)
	}
	if req.Image != nil && strings.TrimSpace(req.Image.Repository) != "" {
		out = append(out, ExecFieldImage)
	}
	if len(req.Command) > 0 {
		out = append(out, ExecFieldCommand)
	}
	if req.Release != nil && !req.Release.Clear && len(req.Release.Command) > 0 {
		out = append(out, ExecFieldRelease)
	}
	if len(req.Files) > 0 {
		out = append(out, ExecFieldFiles)
	}
	if strings.TrimSpace(req.FromService) != "" {
		out = append(out, ExecFieldFromService)
	}
	if req.Previews != nil && req.Previews.Seed != nil {
		out = appendIfSet(out, ExecFieldPreviewSeed, *req.Previews.Seed, "")
	}
	if req.Static != nil {
		out = appendIfSet(out, ExecFieldBuildCmd, req.Static.BuildCmd, "")
		out = appendIfSet(out, ExecFieldStaticBuilder, req.Static.BuilderImage, "")
		out = appendIfSet(out, ExecFieldStaticRuntime, req.Static.RuntimeImage, "")
	}
	if req.Buildpacks != nil {
		out = appendIfSet(out, ExecFieldBuildpackBuilder, req.Buildpacks.BuilderImage, "")
		out = appendIfSet(out, ExecFieldBuildpackLife, req.Buildpacks.LifecycleImage, "")
	}
	if len(req.BuildArgs) > 0 {
		out = append(out, ExecFieldBuildArgs)
	}
	if publishesSecret(nil, nil, req.PublicEnv) {
		out = append(out, ExecFieldPublicEnv)
	}
	out = append(out, ExecEnvSetFields(nil, req.PublicEnv, req.EnvVars, isService)...)
	values := make([]EnvVar, 0, len(req.EnvValues))
	for _, e := range req.EnvValues {
		values = append(values, EnvVar{Name: e.Name, Value: e.Value})
	}
	return append(out, ExecEnvAutoFields(&kube.KusoServiceSpec{PublicEnv: req.PublicEnv, BuildArgs: req.BuildArgs}, values, isService)...)
}

func appendIfSet(out []string, field, want, have string) []string {
	if want = strings.TrimSpace(want); want != "" && want != have {
		return append(out, field)
	}
	return out
}

func normRepoPath(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), "./")
	if p = strings.Trim(p, "/"); p == "." {
		return ""
	}
	return p
}

func normRuntime(rt string) string {
	if rt = strings.TrimSpace(rt); rt == "" {
		return "dockerfile"
	}
	return rt
}

// Env var names that load or choose code, or that a library obeys on its
// own to decide where the app's traffic goes and which certificates it
// trusts (SEC-1/SEC-2/SEC-R2-5). A runtime reads
// them before the app's own code runs (NODE_OPTIONS=--import=…,
// JAVA_TOOL_OPTIONS=-XX:OnOutOfMemoryError=…, LD_PRELOAD, BASH_ENV), or
// the build reads them to pick its commands, packages or toolchain
// (NIXPACKS_START_CMD, BP_*, PIP_INDEX_URL, GOFLAGS=-toolexec=…). Setting
// one is the same capability as setting `command`, so it carries the same
// project admin gate. Values already stored keep working; only a write
// that changes one is gated.
//
// This is a denylist and can't be complete: an editor who knows a
// runtime's rarer hooks may still find one. This file is the one list;
// the web UI and CLI relay the server's refusal.
var execEnvNames = map[string]bool{
	// Node and Bun.
	"NODE_OPTIONS": true, "NODE_PATH": true, "NODE_REPL_EXTERNAL_MODULE": true,
	"BUN_OPTIONS": true,
	// JVM.
	"JAVA_TOOL_OPTIONS": true, "JDK_JAVA_OPTIONS": true, "_JAVA_OPTIONS": true,
	"JAVA_OPTS": true, "JVM_OPTS": true, "CATALINA_OPTS": true,
	"MAVEN_OPTS": true, "GRADLE_OPTS": true, "SBT_OPTS": true,
	// Shells.
	"BASH_ENV": true, "ENV": true, "SHELLOPTS": true, "BASHOPTS": true,
	"PS4": true, "PROMPT_COMMAND": true, "ZDOTDIR": true, "PATH": true,
	// Python.
	"PYTHONPATH": true, "PYTHONHOME": true, "PYTHONSTARTUP": true,
	"PYTHONINSPECT": true, "PYTHONWARNINGS": true, "PYTHONBREAKPOINT": true,
	"PYTHONUSERBASE": true, "PYTHONPLATLIBDIR": true, "GUNICORN_CMD_ARGS": true,
	"UV_INDEX_URL": true, "UV_EXTRA_INDEX_URL": true, "UV_INDEX": true,
	"UV_DEFAULT_INDEX": true, "UV_FIND_LINKS": true,
	// Perl, Ruby, PHP.
	"PERL5OPT": true, "PERL5LIB": true, "PERLLIB": true, "PERL5DB": true,
	"RUBYOPT": true, "RUBYLIB": true,
	"PHPRC": true, "PHP_INI_SCAN_DIR": true,
	// .NET.
	"DOTNET_STARTUP_HOOKS": true, "DOTNET_ADDITIONAL_DEPS": true,
	"LUA_INIT": true, "LUA_PATH": true, "LUA_CPATH": true,
	"ELIXIR_ERL_OPTIONS": true, "ERL_FLAGS": true, "ERL_AFLAGS": true, "ERL_ZFLAGS": true, "ERL_LIBS": true,
	"CLASSPATH": true, "JAVA_HOME": true, "LOADER_PATH": true, "LOGGING_CONFIG": true,
	"BUNDLE_GEMFILE": true, "BUNDLE_PATH": true, "GEM_HOME": true, "GEM_PATH": true,
	// Loaded by libc or OpenSSL.
	"GCONV_PATH": true, "OPENSSL_CONF": true, "OPENSSL_ENGINES": true, "OPENSSL_MODULES": true,
	// Proxies: HTTP clients send requests, and any credentials in the
	// proxy URL, to these without the app asking.
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true, "FTP_PROXY": true,
	"SOCKS_PROXY": true, "SOCKS5_PROXY": true, "GRPC_PROXY": true, "WS_PROXY": true, "WSS_PROXY": true,
	"CGI_HTTP_PROXY": true, "NODE_USE_ENV_PROXY": true,
	// Certificate trust and key logging.
	"NODE_EXTRA_CA_CERTS": true, "NODE_TLS_REJECT_UNAUTHORIZED": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true, "AWS_CA_BUNDLE": true, "HTTPLIB2_CA_CERTS": true,
	"PYTHONHTTPSVERIFY": true, "PERL_LWP_SSL_VERIFY_HOSTNAME": true, "DENO_CERT": true, "DENO_TLS_CA_STORE": true,
	"GIT_SSL_NO_VERIFY": true, "GIT_SSL_CAINFO": true, "SSLKEYLOGFILE": true,
	// Name resolution, and where database clients look for the server.
	"KUSO_PUBLIC_ENV": true, // the names an image publishes into its bundle
	"HOSTALIASES":     true, "LOCALDOMAIN": true, "RES_OPTIONS": true,
	"PGHOSTADDR": true, "PGSERVICE": true, "PGSERVICEFILE": true, "PGSYSCONFDIR": true, "PGSSLROOTCERT": true,
	"LIBMYSQL_PLUGINS": true, "LIBMYSQL_PLUGIN_DIR": true,
	// Toolchains the build runs.
	"MAKEFLAGS": true, "MAKEFILES": true, "GNUMAKEFLAGS": true,
	"CFLAGS": true, "CXXFLAGS": true, "CPPFLAGS": true, "LDFLAGS": true,
	"RUSTUP_DIST_SERVER": true, "RUBYGEMS_HOST": true, "HEX_MIRROR": true,
	"CC": true, "CXX": true, "CPP": true,
	"GOFLAGS": true, "GOPROXY": true, "GOSUMDB": true, "GONOSUMDB": true,
	"GONOSUMCHECK": true, "GOINSECURE": true, "GOPRIVATE": true, "GOTOOLCHAIN": true,
	"RUSTC": true, "RUSTC_WRAPPER": true, "RUSTFLAGS": true,
	"GIT_SSH": true, "GIT_SSH_COMMAND": true, "GIT_ASKPASS": true, "GIT_EXEC_PATH": true,
	"GIT_EXTERNAL_DIFF": true, "GIT_PROXY_COMMAND": true, "GIT_TEMPLATE_DIR": true,
}

// execEnvPrefixes are matched as name prefixes.
var execEnvPrefixes = []string{
	"LD_",                         // dynamic loader: LD_PRELOAD, LD_AUDIT, LD_LIBRARY_PATH
	"NPM_CONFIG_",                 // npm/pnpm config: script-shell, node-options, registry
	"YARN_",                       // yarn config: yarn-path, plugins, registry
	"NIXPACKS_",                   // nixpacks start/build/install commands and packages
	"BP_", "BPE_", "BPL_", "CNB_", // buildpacks build and launch config
	"PIP_",             // pip index and options
	"CORECLR_", "COR_", // .NET profilers
	"CARGO_",         // cargo wrappers and linkers
	"GIT_CONFIG_",    // git config injection (core.sshCommand, …)
	"GLOBAL_AGENT_",  // Node proxy agent
	"UWSGI_",         // uwsgi options, hooks that run commands included
	"SPRING_CONFIG_", // where Spring loads its config from
	"COREPACK_",      // where corepack downloads the package manager
	"CGO_",
	"PRISMA_ENGINES_", "PRISMA_QUERY_ENGINE_", "PRISMA_SCHEMA_ENGINE_", // engine binaries
}

// IsExecEnvName reports whether an env var named name loads or chooses
// code. Matching ignores case: some tools read lowercase forms too
// (npm_config_*), and a false positive only costs an admin approval.
func IsExecEnvName(name string) bool {
	n := strings.ToUpper(strings.TrimSpace(name))
	if execEnvNames[n] {
		return true
	}
	for _, p := range execEnvPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// ExecEnvNameList returns the exact names (sorted) and prefixes that
// IsExecEnvName matches, so clients can warn before the server refuses.
func ExecEnvNameList() (names, prefixes []string) {
	for n := range execEnvNames {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, slices.Clone(execEnvPrefixes)
}

// ExecEnvField is the exec-field label for an env var name.
func ExecEnvField(name string) string { return "env." + name }

// ExecEnvNameFields returns the sorted, de-duplicated exec-field labels
// for the execution-bearing names in names, without comparing values.
// Blind writes (a managed or shared Secret key) use it directly: the
// caller can't see the stored value, and the write replaces it.
func ExecEnvNameFields(names ...string) []string { return execEnvFieldsOf(names) }

func execEnvFieldsOf(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if IsExecEnvName(n) && !seen[n] {
			seen[n] = true
			out = append(out, ExecEnvField(n))
		}
	}
	sort.Strings(out)
	return out
}

// ExecEnvSetFields returns the exec-field labels for the vars in sets
// whose value or ref differs from the stored spec.envVars entry and which
// either load or choose code (IsExecEnvName) or would expose a secret
// (ExecEnvValueField). Re-sending a value already on the CR isn't a
// change. A value held in the managed Secret compares as absent, so
// writing such a name again is gated; non-admins can't read it anyway.
func ExecEnvSetFields(cur []kube.KusoEnvVar, publicEnv []string, sets []EnvVar, isService IsServiceFunc) []string {
	stored := make(map[string]kube.KusoEnvVar, len(cur))
	for _, e := range cur {
		stored[e.Name] = e
	}
	var names, values []string
	for _, e := range sets {
		name := strings.TrimSpace(e.Name)
		if old, ok := stored[name]; ok && (old.Value == e.Value && envValueFromEqual(old.ValueFrom, e.ValueFrom) ||
			e.ValueFrom == nil && sameEnvRef(e.Value, old.ValueFrom)) {
			continue
		}
		if IsExecEnvName(name) {
			names = append(names, name)
		} else if f := ExecEnvValueField(name, e.Value, e.ValueFrom, publicEnv, isService); f != "" {
			values = append(values, f)
		}
	}
	return append(execEnvFieldsOf(names), values...)
}

// RevisionExecFields returns the exec fields replaying a stored revision
// would change on the live object (SEC-4). A revert is a write like any
// other, so a non-admin may not use it to bring back a command, image,
// release hook or code-loading env var an admin once set. env scopes a
// service image revision to one environment (the History "roll back this
// env" action); it is empty for a whole-service replay.
//
// An image replayed onto an environment counts only when the repository
// differs from what the env runs now: an older tag of the same image is a
// rollback, which editors can already do from build history.
func (s *Service) RevisionExecFields(ctx context.Context, project, kind, name, env string, raw []byte) ([]string, error) {
	var snap struct {
		revisionSnapshot
		Patch json.RawMessage `json:"patch"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Informational {
		return nil, nil // the replay refuses these itself
	}
	switch {
	case kind == "service" && env != "":
		var p struct {
			Image *ServiceImageSpec `json:"image"`
		}
		if json.Unmarshal(snap.Patch, &p) != nil || p.Image == nil {
			return nil, nil
		}
		return s.envImageExecFields(ctx, project, name, env, p.Image.Repository)
	case kind == "service" && snap.Op == "":
		req, err := decodeRevisionPatch(snap.Patch)
		if err != nil {
			return nil, nil
		}
		cur, err := s.GetService(ctx, project, name)
		if err != nil {
			return nil, err
		}
		proj, err := s.Get(ctx, project)
		if err != nil {
			return nil, err
		}
		return append(ExecPatchFields(&cur.Spec, proj.Spec.DefaultRepo, req), VolumeExecFields(ctx, s.Kube, cur, req.Volumes)...), nil
	case kind == "service" && snap.Op == revOpEnvVars && snap.EnvVars != nil:
		cur, err := s.GetService(ctx, project, name)
		if err != nil {
			return nil, err
		}
		return execEnvReplayFields(*snap.EnvVars, cur.Spec.EnvVars, cur.Spec.PublicEnv), nil
	case kind == "environment" && snap.Op == revOpEnvOverrides && snap.EnvVars != nil:
		ns, err := s.namespaceFor(ctx, project)
		if err != nil {
			return nil, err
		}
		e, err := s.Kube.GetKusoEnvironment(ctx, ns, envCRNameFor(project, snap.Service, snap.Env))
		if err != nil {
			return nil, fmt.Errorf("get env: %w", err)
		}
		return execEnvReplayFields(*snap.EnvVars, envOverridesOf(e), e.Spec.PublicEnv), nil
	case kind == "environment" && snap.Op == revOpEnvSettings && snap.Settings != nil:
		return s.envOwnSettingsExecFields(ctx, project, snap.revisionSnapshot)
	case kind == "environment" && snap.Op == revOpEnvImage && snap.Image != nil:
		return s.envImageExecFields(ctx, project, snap.Service, snap.Env, snap.Image.Repository)
	case kind == "environment" && snap.Op == revOpEnvBranch:
		return s.envBranchReplayExecFields(ctx, project, snap.revisionSnapshot)
	}
	return nil, nil
}

// execEnvReplayFields compares a snapshot's env list against the current
// one. Masked snapshot values resolve to the current value, so they never
// count as a change.
func execEnvReplayFields(snap, current []kube.KusoEnvVar, publicEnv []string) []string {
	sets := make([]EnvVar, 0, len(snap))
	for _, e := range snap {
		if e.Value == EnvMaskSentinel {
			continue
		}
		sets = append(sets, EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	return ExecEnvSetFields(current, publicEnv, sets, nil)
}

func (s *Service) envImageExecFields(ctx context.Context, project, service, env, repo string) ([]string, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, nil
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, ns, envCRNameFor(project, service, env))
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	if e.Spec.Image != nil && e.Spec.Image.Repository == repo {
		return nil, nil
	}
	return []string{ExecFieldImage}, nil
}

func envValueFromEqual(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}
