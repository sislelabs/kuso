package kusoCli

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
	"kuso/pkg/kusoApi"
)

// `kuso setup agent`: one command that gives a coding agent kuso, on a
// narrow token of its own instead of the person's login.

var setupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Set kuso up for a tool, such as a coding agent",
}

var (
	setupProject   string
	setupEnv       []string
	setupAccess    string
	setupTTL       string
	setupClient    string
	setupTransport string
	setupDir       string
)

// agentClients are the coding agents setup knows how to configure: where
// the skill goes and which file holds the MCP config.
var agentClients = map[string]struct{ skillDir, configFile, title string }{
	"claude-code": {".claude/skills/kuso", ".mcp.json", "Claude Code"},
	"cursor":      {".cursor/skills/kuso", ".cursor/mcp.json", "Cursor"},
	"codex":       {".agents/skills/kuso", ".codex/config.toml", "Codex"},
}

var setupAgentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Give a coding agent kuso in this repo: skill, MCP config and its own narrow token",
	Long: `Sets a coding agent up to drive kuso in this repo, in one go:

  1. installs (or updates) the kuso skill into the repo,
  2. writes the agent's MCP config, pointing at 'kuso mcp --agent <name>'
     (or the instance's hosted /mcp with --transport http),
  3. mints an API token for the agent alone: limited to one project, and
     expiring (30 days by default). Without --env it changes only
     non-production environments and reads production too: status, logs,
     errors, crash reports, builds, events and metrics, never variable
     values, SQL or a shell. It is kept in ~/.kuso/agents, never in the
     repo, and your own login is never handed to the agent.

Every kuso command run inside the repo (its git root) then uses the agent's
token too, so an agent driving the CLI is held to the same scope; 'kuso
version' shows the identity in use. KUSO_AS_ME=1 runs a command on your own
login; setup, login, logout, token and mcp always do.

The token renews itself while the agent uses it: past half its life, the
next 'kuso mcp --agent', or the next kuso command run in the repo, swaps it
for a fresh one of the same scope and length. Once the agent stops using it, it expires within 15 to 30 days
(half to all of --ttl), and revoking it stops it for good.

Running it again keeps the token while it still fits and has more than a
week left, and rewrites only kuso's own entries in the config files. Repos
set up with the same scope share one agent; a repo asking for another scope
while other repos use it gets an agent of its own, named after the scope
(claude-code-shop-read-prod), so the others keep the access they had.

The agent's changes are recorded as agent sessions: 'kuso session list'
shows them and 'kuso session undo' takes one back.`,
	Example: `  kuso setup agent --project shop
  kuso setup agent --project shop --env staging --access deploy
  kuso setup agent --project shop --env production --access read
  kuso setup agent --project shop --client cursor --ttl 7d
  kuso setup agent --project shop --transport http`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		base := strings.TrimRight(resolveAPIURL(), "/")
		if base == "" {
			return fmt.Errorf("no instance configured; run 'kuso login' first")
		}
		dir, err := filepath.Abs(setupDir)
		if err != nil {
			return err
		}
		client := setupClient
		if client == "" {
			client = detectAgentClient(dir)
		}
		cc, ok := agentClients[client]
		if !ok {
			return fmt.Errorf("--client must be claude-code, cursor or codex, got %q", client)
		}
		switch setupAccess {
		case "read", "deploy", "full":
		default:
			return fmt.Errorf("--access must be read, deploy or full, got %q", setupAccess)
		}
		switch setupTransport {
		case "stdio", "http":
		default:
			return fmt.Errorf("--transport must be stdio or http, got %q", setupTransport)
		}
		project := setupProject
		if project == "" {
			project = manifestProject(dir)
		}
		if project == "" {
			return fmt.Errorf("name the project the agent works on: --project <name> ('kuso get projects' lists them)")
		}
		resp, err := api.GetProject(project)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("project %s: %w ('kuso get projects' lists them)", project, err)
		}
		envs := setupEnv
		readProd := false
		if len(envs) == 0 {
			envs = []string{"non-production"}
			readProd = true
		}
		if slices.Contains(envs, "production") {
			// A token can't be limited to production; an agent that reads
			// production gets a read token on the whole project.
			if setupAccess != "read" || len(envs) > 1 {
				return asUsage(fmt.Errorf("an agent may reach production only to read it: kuso setup agent --project %s --env production --access read", project))
			}
			envs = nil
		}
		exp, err := parseExpires(setupTTL)
		if err != nil {
			return fmt.Errorf("--ttl: %w", err)
		}
		root := repoRoot(dir)
		want := agentRecord{Client: client, URL: base, Project: project, Access: setupAccess, Environments: envs, Data: setupAccess == "read", ReadProduction: readProd && setupAccess != "read"}
		baseName := sanitizeName(client + "-" + project)
		name, kept, err := pickAgentName(baseName, want, root)
		if err != nil {
			return err
		}
		want.Name = name
		if name != baseName {
			want.TokenName = "agent:" + client + ":" + project + ":" + scopeSuffix(want)
		}
		prev, _ := loadAgent(name)
		rec, reused, err := ensureAgentToken(want, exp)
		if err != nil {
			return err
		}
		changed := false
		if prev != nil {
			for _, d := range prev.Dirs {
				changed = addAgentDir(&rec, d) || changed
			}
		}
		if addAgentDir(&rec, root) || changed {
			if err := saveAgent(rec); err != nil {
				return fmt.Errorf("store the agent's repo: %w", err)
			}
		}
		left := leaveOtherAgents(rec, root)
		skillRef, skillErr := installSkill(filepath.Join(dir, cc.skillDir))
		configPath := filepath.Join(dir, cc.configFile)
		if err := writeAgentConfig(client, configPath, setupTransport, base, name); err != nil {
			return err
		}
		res := setupAgentResult{
			Client: client, Dir: dir, Config: configPath, Transport: setupTransport, Agent: name, CLIDir: root,
			Token: setupTokenView{ID: rec.ID, Name: rec.TokenName, Scope: rec.scope(), ExpiresAt: rec.ExpiresAt, Reused: reused, File: agentFile(name)},
			Can:   agentCan(rec), Cannot: agentCannot(rec), Left: left,
		}
		if kept != nil {
			res.Kept = &setupKeptAgent{Agent: kept.Name, Scope: kept.scope(), Dirs: otherDirs(*kept, root)}
		}
		if skillErr == nil {
			res.Skill = filepath.Join(dir, cc.skillDir)
			res.SkillRef = skillRef
			_ = recordSkillDir(res.Skill)
		} else {
			res.SkillError = skillErr.Error()
		}
		if setupTransport == "http" && client == "cursor" {
			res.Next = append(res.Next, "export "+mcpTokenVar+"=$(kuso mcp token --agent "+name+")   # in the shell that starts "+cc.title)
		}
		res.Next = append(res.Next, "restart "+cc.title+" in "+dir+" so it loads the skill and the MCP server")
		if outputFormat == "json" {
			return jsonOut(res)
		}
		printSetupAgent(res, cc.title)
		return nil
	},
}

type setupTokenView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	ExpiresAt string `json:"expiresAt"`
	Reused    bool   `json:"reused"`
	File      string `json:"file"`
}

type setupAgentResult struct {
	Client     string         `json:"client"`
	Dir        string         `json:"dir"`
	Agent      string         `json:"agent"`
	Skill      string         `json:"skill,omitempty"`
	SkillRef   string         `json:"skillRef,omitempty"`
	SkillError string         `json:"skillError,omitempty"`
	Config     string         `json:"config"`
	Transport  string         `json:"transport"`
	CLIDir     string         `json:"cliDir"`
	Token      setupTokenView `json:"token"`
	Can        []string       `json:"can"`
	Cannot     []string       `json:"cannot"`
	Next       []string       `json:"next"`
	// Kept is the agent other repos still use, with their scope, when this
	// repo asked for a different one.
	Kept *setupKeptAgent `json:"kept,omitempty"`
	// Left are the agents this repo ran on before and no longer does.
	Left []string `json:"left,omitempty"`
}

type setupKeptAgent struct {
	Agent string   `json:"agent"`
	Scope string   `json:"scope"`
	Dirs  []string `json:"dirs"`
}

func printSetupAgent(r setupAgentResult, title string) {
	fmt.Printf("kuso is set up for %s in %s\n\n", title, r.Dir)
	if r.SkillError == "" {
		fmt.Printf("  skill   %s (%s)\n", relTo(r.Dir, r.Skill), r.SkillRef)
	} else {
		fmt.Printf("  skill   not installed: %s\n          install it later: curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash\n", r.SkillError)
	}
	how := "kuso mcp --agent " + r.Agent
	if r.Transport == "http" {
		how = "the instance's hosted /mcp"
	}
	fmt.Printf("  MCP     %s → %s\n", relTo(r.Dir, r.Config), how)
	fmt.Printf("  CLI     every kuso command run in %s uses the agent's token\n          (%s=1 kuso ... runs one as you)\n", r.CLIDir, asMeEnv)
	state := "new"
	if r.Token.Reused {
		state = "kept"
	}
	fmt.Printf("  token   %s (%s): %s, expires %s\n          stored in %s, not in the repo\n", r.Token.Name, state, r.Token.Scope, r.Token.ExpiresAt, r.Token.File)
	if r.Kept != nil {
		fmt.Printf("  agent   this repo now uses agent %s; agent %s keeps its scope (%s) for:\n", r.Agent, r.Kept.Agent, r.Kept.Scope)
		for _, d := range r.Kept.Dirs {
			fmt.Println("            " + d)
		}
	} else if len(r.Left) > 0 {
		fmt.Printf("  agent   this repo now uses agent %s instead of %s\n", r.Agent, strings.Join(r.Left, ", "))
	}
	fmt.Println()
	fmt.Println("The agent can:")
	for _, c := range r.Can {
		fmt.Println("  - " + c)
	}
	fmt.Println("It can't:")
	for _, c := range r.Cannot {
		fmt.Println("  - " + c)
	}
	fmt.Println("\nNext:")
	for _, n := range r.Next {
		fmt.Println("  " + n)
	}
}

func relTo(dir, p string) string {
	if r, err := filepath.Rel(dir, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

func agentCan(r agentRecord) []string {
	where := "in " + r.Project + "'s " + strings.Join(r.Environments, ", ") + " environments"
	switch r.Access {
	case "read":
		out := []string{"see status, builds, logs and metrics of " + r.Project + ", production included"}
		if r.Data {
			out = append(out, "read its databases with SQL in a read-only transaction, and variables' plain values, if you are its admin")
		}
		return out
	}
	var out []string
	if r.ReadProduction {
		out = append(out, "read production too: status, logs, errors, crash reports, builds, events and metrics (not variable values, SQL or a shell)")
	}
	if r.Access == "deploy" {
		return append(out, "see status, builds, logs and crons "+where, "build, restart and roll back "+where)
	}
	return append(out, "see status, builds, logs and crons "+where, "build, restart, roll back and set variables and secrets "+where,
		"edit, run and delete the crons that run "+where)
}

func agentCannot(r agentRecord) []string {
	out := []string{"touch other projects, tokens, users or the instance"}
	if r.Access == "read" {
		return append(out, "change anything, or see secret values")
	}
	if !slices.Contains(r.Environments, "production") {
		out = append(out, "change production: anything that could, a person with access has to do")
		if !r.ReadProduction {
			out = append(out, "read production's logs or status ('kuso setup agent --project "+r.Project+"' without --env gives an agent that does)")
		}
	}
	out = append(out, "change service settings, domains or addons, or create and delete environments (those touch every environment)",
		"create crons (a new service cron runs as production), or touch one that mounts production's secrets")
	return out
}

// detectAgentClient guesses the agent a repo is set up for.
func detectAgentClient(dir string) string {
	switch {
	case isDir(filepath.Join(dir, ".cursor")):
		return "cursor"
	case isDir(filepath.Join(dir, ".codex")):
		return "codex"
	}
	return "claude-code"
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// manifestProject is the project the repo's kuso.yml names, "" without one.
func manifestProject(dir string) string {
	p, _, err := resolveManifestPath(dir)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	m := regexp.MustCompile(`(?m)^project:\s*["']?([A-Za-z0-9-]+)`).FindSubmatch(b)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// agentRecord is one agent's token, kept in ~/.kuso/agents/<name>.json.
type agentRecord struct {
	Name         string   `json:"name"`
	Client       string   `json:"client"`
	URL          string   `json:"url"`
	Project      string   `json:"project"`
	Access       string   `json:"access"`
	Environments []string `json:"environments"`
	Data         bool     `json:"data,omitempty"`
	// ReadProduction: the token limited to Environments also reads
	// production (status, logs, errors, builds, events, metrics).
	ReadProduction bool   `json:"readProduction,omitempty"`
	ID             string `json:"id"`
	TokenName      string `json:"tokenName"`
	Token          string `json:"token"`
	ExpiresAt      string `json:"expiresAt"`
	// Dirs are the repos whose kuso commands run on this token.
	Dirs []string `json:"dirs,omitempty"`
}

func (r agentRecord) scope() string {
	return scopeText(r.Access, []string{r.Project}, r.Environments, r.Data, r.ReadProduction)
}

var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func agentFile(name string) string {
	return filepath.Join(homeDir(), ".kuso", "agents", name+".json")
}

func loadAgent(name string) (*agentRecord, error) {
	if !agentNameRE.MatchString(name) {
		return nil, fmt.Errorf("not an agent name: %q", name)
	}
	b, err := os.ReadFile(agentFile(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no agent %q on this machine; run 'kuso setup agent' in the repo", name)
	}
	if err != nil {
		return nil, err
	}
	var r agentRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("read %s: %w", agentFile(name), err)
	}
	return &r, nil
}

func saveAgent(r agentRecord) error {
	p := agentFile(r.Name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+r.Name+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// renewAgent swaps the agent's token for a fresh one of the same scope and
// lifetime once less than half its life is left, so an agent in use never
// needs setting up again. A failure leaves the old token in place and says
// so on stderr: stdout may be an MCP stream or a header helper's answer.
func renewAgent(rec *agentRecord) {
	iat, exp, ok := jwtTimes(rec.Token)
	if ok && !time.Now().Before(exp) {
		fmt.Fprintf(os.Stderr, "kuso: agent %s's token expired at %s; mint a new one with: %s\n", rec.Name, exp.UTC().Format(time.RFC3339), setupAgentAgain(*rec))
		return
	}
	if !ok || !renewDue(iat, exp, time.Now()) {
		return
	}
	next, err := renewAgentToken(*rec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kuso: could not renew agent %s's token, still using it until %s: %v\n", rec.Name, exp.UTC().Format(time.RFC3339), err)
		return
	}
	*rec = next
}

// setupAgentAgain is the command that mints rec's agent a new token of
// the same scope.
func setupAgentAgain(rec agentRecord) string {
	cmd := "kuso setup agent --project " + rec.Project + " --client " + rec.Client
	switch {
	case len(rec.Environments) == 0 && rec.Access == "read":
		cmd += " --env production"
	case len(rec.Environments) > 0 && (!sameSet(rec.Environments, []string{"non-production"}) || !rec.ReadProduction):
		cmd += " --env " + strings.Join(rec.Environments, ",")
	}
	if rec.Access != "" && rec.Access != "full" {
		cmd += " --access " + rec.Access
	}
	return cmd
}

func sameAgentScope(a, b agentRecord) bool {
	return a.Project == b.Project && a.Access == b.Access && a.Data == b.Data && a.ReadProduction == b.ReadProduction && sameSet(a.Environments, b.Environments)
}

// otherDirs are the repos besides root that run on rec.
func otherDirs(rec agentRecord, root string) []string {
	var out []string
	for _, d := range rec.Dirs {
		if d != root {
			out = append(out, d)
		}
	}
	return out
}

// scopeSuffix names a scope inside an agent's name: read-prod, deploy-staging.
func scopeSuffix(r agentRecord) string {
	envs := slices.Clone(r.Environments)
	slices.Sort(envs)
	for i, e := range envs {
		if e == "non-production" {
			envs[i] = "nonprod"
		}
	}
	if len(envs) == 0 {
		envs = []string{"prod"}
	}
	return sanitizeName(r.Access + "-" + strings.Join(envs, "-"))
}

// pickAgentName is the agent root runs on for want's scope. Repos set up
// with the same scope share one agent. A repo asking for another scope
// while other repos run on the base agent gets an agent of its own, named
// after the scope, so their access never changes behind their back; kept
// is then that base agent.
func pickAgentName(base string, want agentRecord, root string) (name string, kept *agentRecord, err error) {
	prev, _ := loadAgent(base)
	if prev == nil || sameAgentScope(*prev, want) {
		return base, nil, nil
	}
	scoped := base + "-" + scopeSuffix(want)
	if len(scoped) > 63 {
		scoped = strings.TrimRight(scoped[:63], "-")
	}
	cur, _ := loadAgent(scoped)
	if cur != nil && sameAgentScope(*cur, want) {
		return scoped, nil, nil
	}
	if len(otherDirs(*prev, root)) == 0 {
		return base, nil, nil
	}
	if cur != nil && cur.Project != want.Project {
		return "", nil, fmt.Errorf("agent %s, which this scope would get, belongs to project %s; set this repo up with the scope agent %s has (%s)",
			scoped, cur.Project, base, prev.scope())
	}
	return scoped, prev, nil
}

// leaveOtherAgents takes root off the client's other agents for the
// project, so the CLI in root runs on one agent. One left with no repo is
// revoked and removed: nothing runs on it any more.
func leaveOtherAgents(rec agentRecord, root string) []string {
	paths, _ := filepath.Glob(filepath.Join(homeDir(), ".kuso", "agents", "*.json"))
	var left []string
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".json")
		if name == rec.Name {
			continue
		}
		other, err := loadAgent(name)
		if err != nil || other.Client != rec.Client || other.Project != rec.Project || other.URL != rec.URL || !slices.Contains(other.Dirs, root) {
			continue
		}
		other.Dirs = otherDirs(*other, root)
		left = append(left, other.Name)
		if len(other.Dirs) > 0 {
			_ = saveAgent(*other)
			continue
		}
		if other.ID != "" {
			_, _ = api.DeleteToken(other.ID)
		}
		_ = os.Remove(p)
	}
	return left
}

// renewDue: past half its lifetime, at least a day old (the server renews a
// token once a day) and not expired yet.
func renewDue(iat, exp, now time.Time) bool {
	return now.Before(exp) && now.Sub(iat) >= 24*time.Hour && now.After(iat.Add(exp.Sub(iat)/2))
}

// jwtTimes reads iat and exp from a JWT without checking it; the server
// does that.
func jwtTimes(tok string) (iat, exp time.Time, ok bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return iat, exp, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return iat, exp, false
	}
	var c struct {
		IAT float64 `json:"iat"`
		EXP float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &c) != nil || c.IAT == 0 || c.EXP == 0 {
		return iat, exp, false
	}
	sec := func(f float64) time.Time { return time.UnixMilli(int64(f * 1000)) }
	return sec(c.IAT), sec(c.EXP), true
}

func renewAgentToken(rec agentRecord) (agentRecord, error) {
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(rec.URL, "/")+"/api/tokens/self/renew", nil)
	if err != nil {
		return rec, err
	}
	req.Header.Set("Authorization", "Bearer "+rec.Token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return rec, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode == http.StatusConflict {
		// Another process renewed it first; its file has the new one.
		if cur, err := loadAgent(rec.Name); err == nil && cur.Token != rec.Token {
			return *cur, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return rec, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var got struct {
		ID        string `json:"id"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Token == "" {
		return rec, fmt.Errorf("decode the renewed token: %v", err)
	}
	rec.ID, rec.Token, rec.ExpiresAt = got.ID, got.Token, got.ExpiresAt
	if err := saveAgent(rec); err != nil {
		return rec, fmt.Errorf("store the renewed token (it is live on the server; rerun kuso setup agent): %w", err)
	}
	return rec, nil
}

// agentTokenMinLife is how long a kept token must still be valid; a
// shorter one is replaced.
const agentTokenMinLife = 7 * 24 * time.Hour

// ensureAgentToken keeps the agent's stored token when it still exists on
// the server with the same scope and enough life left; otherwise it mints
// a new one and revokes the old.
func ensureAgentToken(want agentRecord, exp time.Time) (agentRecord, bool, error) {
	old, _ := loadAgent(want.Name)
	if old != nil && old.URL == want.URL && sameAgentScope(*old, want) && tokenLive(old.ID) {
		if t, err := time.Parse(time.RFC3339, old.ExpiresAt); err == nil && time.Until(t) > agentTokenMinLife {
			return *old, true, nil
		}
	}
	tokenName := want.TokenName
	if tokenName == "" {
		tokenName = "agent:" + want.Client + ":" + want.Project
	}
	resp, err := api.CreateToken(kusoApi.CreateTokenRequest{
		Name: tokenName, ExpiresAt: exp.UTC().Format(time.RFC3339), Access: want.Access,
		Projects: []string{want.Project}, Environments: want.Environments, Data: want.Data, ReadProduction: want.ReadProduction,
	})
	if err := checkRespErr(resp, err); err != nil {
		return want, false, fmt.Errorf("mint the agent's token: %w (it needs your own login, not a token limited in scope)", err)
	}
	var got struct {
		ID           string   `json:"id"`
		Token        string   `json:"token"`
		ExpiresAt    string   `json:"expiresAt"`
		Access       string   `json:"access"`
		Projects     []string `json:"projects"`
		Environments []string `json:"environments"`
		Data         bool     `json:"data"`
		// ReadProduction is false from a server that predates it: the
		// agent then can't read production, which is narrower, not wider.
		ReadProduction bool `json:"readProduction"`
	}
	if err := json.Unmarshal(resp.Body(), &got); err != nil || got.Token == "" {
		return want, false, fmt.Errorf("decode the new token: %v", err)
	}
	if got.Access != want.Access || !sameSet(got.Projects, []string{want.Project}) || !sameSet(got.Environments, want.Environments) {
		if got.ID != "" {
			_, _ = api.DeleteToken(got.ID)
		}
		return want, false, fmt.Errorf("the server issued a wider token than asked for (it predates token scopes); it was revoked. Upgrade the server")
	}
	if want.ReadProduction && !got.ReadProduction {
		fmt.Fprintln(os.Stderr, "kuso: the server predates agents that read production; this agent reaches only its own environments until the server is upgraded")
	}
	rec := want
	rec.ID, rec.TokenName, rec.Token, rec.ExpiresAt, rec.Data, rec.ReadProduction = got.ID, tokenName, got.Token, got.ExpiresAt, got.Data, got.ReadProduction
	if err := saveAgent(rec); err != nil {
		if got.ID != "" {
			_, _ = api.DeleteToken(got.ID)
		}
		return want, false, fmt.Errorf("store the agent's token: %w", err)
	}
	if old != nil && old.ID != "" && old.ID != rec.ID && old.URL == want.URL {
		_, _ = api.DeleteToken(old.ID)
	}
	return rec, false, nil
}

// tokenLive reports whether the caller still has a token with this id.
func tokenLive(id string) bool {
	if id == "" {
		return false
	}
	resp, err := api.ListTokens()
	if err != nil || resp.StatusCode() != http.StatusOK {
		return false
	}
	var items []struct {
		ID       string `json:"id"`
		IsActive *bool  `json:"isActive"`
	}
	if json.Unmarshal(resp.Body(), &items) != nil {
		return false
	}
	for _, t := range items {
		if t.ID == id {
			return t.IsActive == nil || *t.IsActive
		}
	}
	return false
}

// skillBase is where the skill is downloaded from; tests swap it.
var skillBase = "https://raw.githubusercontent.com/sislelabs/kuso"

var releaseTagRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// installSkill puts the kuso skill in dir, the same files install.sh
// fetches: SKILL.md and the references its FILES list names, from this
// CLI's release tag (main for a dev build, or when the tag has none).
// Everything is fetched before anything is replaced.
func installSkill(dir string) (string, error) {
	refs := []string{"main"}
	if v := version.GetVersion(); releaseTagRE.MatchString(v) {
		refs = []string{v, "main"}
	}
	var lastErr error
	for _, ref := range refs {
		files, err := fetchSkill(ref)
		if err != nil {
			lastErr = err
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		// A repo can carry links that lead out of it; replace them, never
		// follow them.
		refsDir := filepath.Join(dir, "references")
		if st, err := os.Lstat(refsDir); err == nil && !st.IsDir() {
			if err := os.Remove(refsDir); err != nil {
				return "", err
			}
		}
		// Only what the last install wrote: the user may keep notes there.
		for _, rel := range installedReferences(dir) {
			if _, again := files[rel]; !again {
				_ = os.Remove(filepath.Join(dir, filepath.FromSlash(rel)))
			}
		}
		stamped := ""
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			b := files[rel]
			if rel != "SKILL.md" {
				stamped += " " + rel
			}
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return "", err
			}
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if err := os.WriteFile(p, b, 0o644); err != nil {
				return "", err
			}
		}
		stamp := fmt.Sprintf("ref: %s\ninstalledAt: %s\nsource: %s/%s/skills/kuso/SKILL.md\nfiles:%s\n", ref, time.Now().UTC().Format(time.RFC3339), skillBase, ref, stamped)
		stampPath := filepath.Join(dir, ".installed")
		if err := os.Remove(stampPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := os.WriteFile(stampPath, []byte(stamp), 0o644); err != nil {
			return "", err
		}
		return ref, nil
	}
	return "", lastErr
}

var skillRefRE = regexp.MustCompile(`^references/[A-Za-z0-9._-]+\.md$`)

// installedReferences are the reference files the last install put in dir,
// from the "files:" line both installers stamp; none before they did.
func installedReferences(dir string) []string {
	b, _ := os.ReadFile(filepath.Join(dir, ".installed"))
	for line := range strings.Lines(string(b)) {
		if list, ok := strings.CutPrefix(line, "files:"); ok {
			return slices.DeleteFunc(strings.Fields(list), func(rel string) bool { return !skillRefRE.MatchString(rel) })
		}
	}
	return nil
}

func fetchSkill(ref string) (map[string][]byte, error) {
	c := &http.Client{Timeout: 20 * time.Second}
	get := func(rel string) ([]byte, error) {
		resp, err := c.Get(skillBase + "/" + ref + "/skills/kuso/" + rel)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: HTTP %d", rel, resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	}
	skill, err := get("SKILL.md")
	if err != nil {
		return nil, fmt.Errorf("download the skill (%s): %w", ref, err)
	}
	out := map[string][]byte{"SKILL.md": skill}
	list, err := get("FILES")
	if err != nil {
		if bytes.Contains(skill, []byte("references/")) {
			return nil, fmt.Errorf("download the skill's file list (%s): %w", ref, err)
		}
		return out, nil
	}
	for _, rel := range strings.Split(string(list), "\n") {
		rel = strings.TrimSpace(rel)
		if rel == "" || rel == "SKILL.md" {
			continue
		}
		if !skillRefRE.MatchString(rel) {
			return nil, fmt.Errorf("the skill's file list names %q, which isn't a reference file", rel)
		}
		b, err := get(rel)
		if err != nil {
			return nil, fmt.Errorf("download the skill (%s): %w", ref, err)
		}
		out[rel] = b
	}
	return out, nil
}

// kusoCommand is how a config file starts the CLI: by name when it is on
// PATH, so the file works on every machine, else by this binary's path.
func kusoCommand() string {
	if p, err := exec.LookPath("kuso"); err == nil && p != "" {
		return "kuso"
	}
	if self, err := os.Executable(); err == nil {
		return self
	}
	return "kuso"
}

// writeAgentConfig sets kuso's entry in the client's MCP config, keeping
// everything else in the file.
func writeAgentConfig(client, path, transport, base, agent string) error {
	cmd := kusoCommand()
	stdioArgs := []string{"mcp", "--agent", agent}
	if client == "codex" {
		var block string
		if transport == "http" {
			// Codex runs the helper for its headers, so a renewed token is
			// picked up without the shell export Cursor still needs.
			block = fmt.Sprintf("[mcp_servers.kuso]\nurl = %q\nhttp_headers_helper = %q\n", base+"/mcp", cmd+" mcp token --agent "+agent+" --header")
		} else {
			block = fmt.Sprintf("[mcp_servers.kuso]\ncommand = %q\nargs = [%q, %q, %q]\n", cmd, stdioArgs[0], stdioArgs[1], stdioArgs[2])
		}
		return writeTOMLBlock(path, block)
	}
	var entry map[string]any
	switch {
	case transport == "http" && client == "claude-code":
		entry = map[string]any{"type": "http", "url": base + "/mcp", "headersHelper": cmd + " mcp token --agent " + agent + " --header"}
	case transport == "http":
		entry = map[string]any{"url": base + "/mcp", "headers": map[string]string{"Authorization": "Bearer ${env:" + mcpTokenVar + "}"}}
	case client == "claude-code":
		entry = map[string]any{"type": "stdio", "command": cmd, "args": stdioArgs}
	default:
		entry = map[string]any{"command": cmd, "args": stdioArgs}
	}
	return writeJSONServer(path, entry)
}

func writeJSONServer(path string, entry map[string]any) error {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if !json.Valid(b) {
			return fmt.Errorf("%s isn't valid JSON, so it was left alone", path)
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber() // a float64 rounds other servers' large integers
		if err := dec.Decode(&doc); err != nil {
			return fmt.Errorf("%s isn't a JSON object, so it was left alone: %w", path, err)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok && doc["mcpServers"] != nil {
		return fmt.Errorf("mcpServers in %s isn't an object, so the file was left alone", path)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	if servers == nil {
		servers = map[string]any{}
	}
	servers["kuso"] = entry
	doc["mcpServers"] = servers
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

const (
	tomlBegin = "# >>> kuso (written by kuso setup agent)"
	tomlEnd   = "# <<< kuso"
)

// A TOML key may be bare or quoted, with space around the dots.
var (
	tomlServers = `(?:mcp_servers|"mcp_servers"|'mcp_servers')`
	tomlKuso    = `(?:kuso|"kuso"|'kuso')`

	tomlKusoTableRE    = regexp.MustCompile(`^\s*\[\s*` + tomlServers + `\s*\.\s*` + tomlKuso + `\s*[\].]`)
	tomlServersTableRE = regexp.MustCompile(`^\s*\[\s*` + tomlServers + `\s*\]`)
	tomlKusoKeyRE      = regexp.MustCompile(`^\s*` + tomlKuso + `\s*[.=]`)
	// An inline mcp_servers = {…} can't be extended by a table either.
	tomlRootKeyRE = regexp.MustCompile(`^\s*` + tomlServers + `\s*(?:=|\.\s*` + tomlKuso + `\s*[.=])`)
)

// tomlHasKusoServer reports whether s already defines mcp_servers.kuso, in
// any of the ways TOML can write it.
func tomlHasKusoServer(s string) bool {
	root, servers, quote := true, false, ""
	for line := range strings.Lines(s) {
		if quote != "" { // inside a multi-line string
			if strings.Contains(line, quote) {
				quote = ""
			}
			continue
		}
		switch {
		case tomlKusoTableRE.MatchString(line),
			root && tomlRootKeyRE.MatchString(line),
			servers && tomlKusoKeyRE.MatchString(line):
			return true
		case strings.HasPrefix(strings.TrimSpace(line), "["):
			root, servers = false, tomlServersTableRE.MatchString(line)
		}
		for _, q := range []string{`"""`, "'''"} {
			if strings.Count(line, q) == 1 {
				quote = q
				break
			}
		}
	}
	return false
}

// writeTOMLBlock replaces kuso's marked block, or appends one. A kuso
// table written by hand is left for the person to remove: two would make
// the file invalid.
func writeTOMLBlock(path, block string) error {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s := string(raw)
	begin, end := strings.Index(s, tomlBegin), strings.Index(s, tomlEnd)
	outside := s
	if begin >= 0 && end > begin {
		outside = s[:begin] + s[end+len(tomlEnd):]
	}
	if tomlHasKusoServer(outside) {
		return fmt.Errorf("%s already sets mcp_servers.kuso; remove it and run this again", path)
	}
	wrapped := tomlBegin + "\n" + block + tomlEnd
	if begin >= 0 && end > begin {
		s = s[:begin] + wrapped + s[end+len(tomlEnd):]
	} else {
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		if s != "" {
			s += "\n"
		}
		s += wrapped + "\n"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(s), 0o644)
}

// agentSession is a fresh session id for one run of an agent.
func agentSession(client string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return client + ":" + hex.EncodeToString(b)
}

var (
	mcpAgent       string
	mcpTokenHeader bool
)

var mcpTokenCmd = &cobra.Command{
	Use:   "token --agent <name>",
	Short: "Print an agent's API token (for MCP clients that read it from the environment)",
	Long: `Print the token 'kuso setup agent' made for an agent. With --header it
prints the HTTP headers instead, as JSON, which is what Claude Code's
headersHelper reads.`,
	Example: `  export KUSO_MCP_TOKEN=$(kuso mcp token --agent cursor-shop)
  kuso mcp token --agent claude-code-shop --header`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if mcpAgent == "" {
			return fmt.Errorf("--agent is required ('ls ~/.kuso/agents' lists them)")
		}
		rec, err := loadAgent(mcpAgent)
		if err != nil {
			return err
		}
		renewAgent(rec)
		if !mcpTokenHeader {
			fmt.Println(rec.Token)
			return nil
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{
			"Authorization":       "Bearer " + rec.Token,
			kusoApi.SessionHeader: agentSession(rec.Client),
		})
	},
}

func init() {
	rootCmd.AddCommand(setupCmd)
	setupCmd.AddCommand(setupAgentCmd)
	f := setupAgentCmd.Flags()
	f.StringVar(&setupProject, "project", "", "the project the agent works on (default: the one kuso.yml names)")
	f.StringSliceVar(&setupEnv, "env", nil, "environments it may change: non-production (default), or names like staging (repeatable); production only with --access read")
	f.StringVar(&setupAccess, "access", "full", "what it may do there: read, deploy (build, restart, roll back) or full (also variables and secrets)")
	f.StringVar(&setupTTL, "ttl", "30d", "how long the token lives unused (it renews while used, once it is a day old): 30d, 7d, 2027-01-01")
	f.StringVar(&setupClient, "client", "", "claude-code, cursor or codex (default: detected from the repo, else claude-code)")
	f.StringVar(&setupTransport, "transport", "stdio", "stdio (runs kuso mcp) or http (the instance's hosted /mcp)")
	f.StringVar(&setupDir, "dir", ".", "the repo to set up")
	setupAgentCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	_ = setupAgentCmd.RegisterFlagCompletionFunc("client", cobra.FixedCompletions([]string{"claude-code", "cursor", "codex"}, cobra.ShellCompDirectiveNoFileComp))
	_ = setupAgentCmd.RegisterFlagCompletionFunc("access", cobra.FixedCompletions([]string{"read", "deploy", "full"}, cobra.ShellCompDirectiveNoFileComp))
	_ = setupAgentCmd.RegisterFlagCompletionFunc("transport", cobra.FixedCompletions([]string{"stdio", "http"}, cobra.ShellCompDirectiveNoFileComp))

	mcpCmd.AddCommand(mcpTokenCmd)
	mcpTokenCmd.Flags().StringVar(&mcpAgent, "agent", "", "the agent's name, from kuso setup agent")
	mcpTokenCmd.Flags().BoolVar(&mcpTokenHeader, "header", false, "print the request headers as JSON")
}
