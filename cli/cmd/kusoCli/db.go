package kusoCli

// `kuso db port-forward` (alias `pf`) opens a local TCP listener and
// tunnels every accepted connection through the kuso server's
// /ws/projects/{p}/addons/{a}/portforward WebSocket to the addon's
// pod. So a developer can run psql / TablePlus / pg_dump against a
// cluster-internal database without it being publicly reachable.
//
// `kuso db connect` is a convenience wrapper: opens the tunnel on an
// auto-picked local port, fetches the addon's conn secret,
// and prints a localhost-rewritten DSN the user copies into
// their tool. With --exec it execs the matching client (psql/redis-cli/mongosh) directly.
//
// The server decides who may reach which addon, for the tunnel and for
// the conn secret alike (handlers/addon_tunnel.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
)

var dbCmd = &cobra.Command{
	Use:   "db",
	Short: "Connect to an addon database from your local environment",
	Long: `Connect to a project addon (postgres, redis, mongo, ...) from your
laptop without exposing the database publicly. The kuso server proxies
a single TCP stream per opened connection.

Project admins can connect to any addon of the project, editors to addons that
belong to a non-production environment and that production doesn't use. Access limited to environments reaches
those environments' own addons.`,
}

var (
	pfLocalPort int
	pfBindAddr  string
)

var pfCmd = &cobra.Command{
	Use:     "port-forward <project> <addon>",
	Aliases: []string{"pf"},
	Short:   "Open a local TCP listener tunnelled to an addon pod",
	Long: `Opens a local TCP listener and forwards every accepted connection
through the kuso server to the addon's pod. The tunnel stays open until
Ctrl-C; multiple concurrent connections (e.g. psql tabs) are supported.

By default the listener picks a free local port. Use --port to pin it.`,
	Example: `  kuso db pf myproj db
  kuso db pf myproj db --port 5433
  psql "postgres://kuso:<password>@localhost:5433/myproj"`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := probeTunnel(args[0], args[1]); err != nil {
			return err
		}
		return runPortForward(args[0], args[1], pfBindAddr, pfLocalPort, "")
	},
}

// probeTunnel opens one stream and closes it. Each connection dials its own,
// so an unknown addon or an expired login would otherwise show only once a
// client connects.
func probeTunnel(project, addon string) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	wsURL, err := buildPortForwardURL(tunnelKey{Project: project, Addon: addon})
	if err != nil {
		return err
	}
	ws, err := dialTunnel(context.Background(), wsURL, api.BearerToken())
	if err != nil {
		return err
	}
	return ws.Close()
}

var (
	connectExec bool
)

var dbConnectCmd = &cobra.Command{
	Use:   "connect <project> <addon>",
	Short: "Open a tunnel and print (or exec) a localhost connection string",
	Long: `Opens a port-forward to the addon and prints a localhost-rewritten
DSN you can paste into psql / TablePlus / pg_dump / etc. With --exec
the matching client (psql for postgres, redis-cli for redis, mongosh for
mongo) is run directly against the tunnel. For a clickhouse addon --exec
opens a built-in HTTP shell (reads SQL on stdin) since the tunnel carries
ClickHouse's HTTP interface — handy for running schema migrations:

  kuso db connect myproj analytics --exec < migrations/001_init.sql

Who may connect to what is in 'kuso db --help'.`,
	Example: `  kuso db connect myproj db
  kuso db connect myproj db --exec
  kuso db connect myproj clickhouse --exec < schema.sql`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runConnect(args[0], args[1], connectExec)
	},
}

func init() {
	pfCmd.Flags().IntVar(&pfLocalPort, "port", 0, "local port to bind (0 = pick a free one)")
	pfCmd.Flags().StringVar(&pfBindAddr, "bind", "127.0.0.1", "local address to bind")
	dbConnectCmd.Flags().BoolVar(&connectExec, "exec", false, "exec the matching client (psql/redis-cli/mongosh) against the tunnel")
	dbCmd.AddCommand(pfCmd)
	dbCmd.AddCommand(dbConnectCmd)
	rootCmd.AddCommand(dbCmd)
}

// runPortForward opens the local TCP listener and tunnels each
// accepted connection through a fresh WebSocket to the kuso server.
// onReady, when non-nil, is called once the listener is up with the
// chosen local port — used by `kuso db connect` to print the DSN.
func runPortForward(project, addon, bindAddr string, localPort int, _exec string) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	wsURL, err := buildPortForwardURL(tunnelKey{Project: project, Addon: addon})
	if err != nil {
		return err
	}
	tok := api.BearerToken()
	if tok == "" {
		return fmt.Errorf("no bearer token; run 'kuso login' first")
	}

	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bindAddr, localPort))
	if err != nil {
		return fmt.Errorf("local listen: %w", err)
	}
	defer listener.Close()
	chosen := listener.Addr().(*net.TCPAddr)
	fmt.Fprintf(os.Stderr, "[kuso] forwarding %s:%d → %s/%s (Ctrl-C to stop)\n", chosen.IP, chosen.Port, project, addon)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// SIGINT/SIGTERM unwinds the accept loop. Closing the listener is
	// the clean signal here — Accept returns an error and we exit.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Fprintln(os.Stderr, "[kuso] shutting down")
		cancel()
		_ = listener.Close()
	}()

	return serveTunnel(ctx, listener, wsURL, tok)
}

// buildPortForwardURL turns the API base URL into the WS URL for the
// addon port-forward route. Mirrors the http→ws scheme rewrite the
// logs CLI does.
func buildPortForwardURL(k tunnelKey) (string, error) {
	base := api.BaseURL()
	if base == "" {
		return "", fmt.Errorf("no API URL configured")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse base url: %w", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") +
		fmt.Sprintf("/ws/projects/%s/addons/%s/portforward",
			url.PathEscape(k.Project), url.PathEscape(k.Addon))
	q := url.Values{}
	if k.Target != "" {
		q.Set("target", k.Target)
	}
	if k.Port != 0 {
		q.Set("port", strconv.Itoa(k.Port))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// proxyOneConnection opens a fresh WebSocket and bridges the local
// TCP conn to it for the lifetime of the local conn. Each accepted
// local connection gets its own WS — matches how kube port-forward
// multiplexes underneath and keeps the bridge simple.
func proxyOneConnection(ctx context.Context, local net.Conn, wsURL, tok string) error {
	ws, err := dialTunnel(ctx, wsURL, tok)
	if err != nil {
		return err
	}
	defer ws.Close()

	done := make(chan struct{}, 2)

	// local → ws
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 32*1024)
		for {
			n, err := local.Read(buf)
			if n > 0 {
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// ws → local
	//
	// Only BinaryMessage frames are tunnel payload. The server uses a
	// TextMessage frame to report an out-of-band setup failure (e.g. the
	// kube pods/portforward dial was rejected); writing that human string
	// into the TCP socket corrupts the wrapped protocol — Postgres then
	// reports a meaningless "connection terminated unexpectedly". Surface
	// text frames to stderr and tear the bridge down instead.
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if mt != websocket.BinaryMessage {
				if len(msg) > 0 {
					fmt.Fprintf(os.Stderr, "[kuso] tunnel: %s\n", strings.TrimSpace(string(msg)))
				}
				return
			}
			if _, werr := local.Write(msg); werr != nil {
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
	case <-done:
	}
	return nil
}

// runConnect opens a tunnel on a free local port, fetches the addon
// conn-secret, and either prints the rewritten DSN or execs the
// matching client tool against it.
func runConnect(project, addon string, doExec bool) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}

	// Fetch the addon's plaintext conn secret. The server's 403 says what
	// is missing.
	resp, err := api.RawGet(fmt.Sprintf("/api/projects/%s/addons/%s/secret",
		url.PathEscape(project), url.PathEscape(addon)))
	if err := checkRespErr(resp, err); err != nil {
		return fmt.Errorf("fetch addon secret: %w", err)
	}
	secret, err := decodeAddonSecret(resp.Body())
	if err != nil {
		return fmt.Errorf("decode secret: %w", err)
	}

	// Pick a free local port up front so we can print a deterministic
	// DSN before the user runs the client.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("local listen: %w", err)
	}
	localPort := l.Addr().(*net.TCPAddr).Port
	l.Close()

	// Build the localhost-rewritten connection string from the
	// addon's secret. We rewrite the canonical DSN (DATABASE_URL /
	// REDIS_URL / MONGO_URL / …) by replacing the host:port with
	// our chosen localhost:port.
	kindHint, dsn := localDSNFromSecret(secret, localPort)
	if dsn == "" {
		return fmt.Errorf("could not derive a connection string from the addon secret (kind %q)", kindHint)
	}

	if doExec {
		// Print the DSN to stderr (so a piped psql output stays clean
		// on stdout) and launch the matching client. ClickHouse has no
		// native client on the HTTP tunnel — we run a built-in HTTP shell.
		client := clientForKind(kindHint)
		if kindHint == "clickhouse" {
			client = "clickhouse HTTP shell"
		}
		if client == "" {
			return fmt.Errorf("no built-in client for kind %q; run without --exec and use the printed DSN with your own tool", kindHint)
		}
		fmt.Fprintf(os.Stderr, "[kuso] tunnel + %s → %s\n", client, dsn)
	} else {
		fmt.Fprintf(os.Stderr, "[kuso] tunnel ready. Connect with:\n")
		fmt.Println(dsn)
	}

	// Open the tunnel in a goroutine — runPortForward blocks on the
	// listener. The user's client connects to localhost:localPort.
	tunnelDone := make(chan error, 1)
	go func() {
		tunnelDone <- runPortForward(project, addon, "127.0.0.1", localPort, "")
	}()

	if doExec {
		// Wait a moment for the listener to be up, then exec the
		// client. The simplest robust signal is a quick TCP probe.
		if err := waitListening("127.0.0.1", localPort); err != nil {
			return err
		}
		return runClientFor(kindHint, dsn)
	}
	return <-tunnelDone
}

// decodeAddonSecret parses the GET /addons/{addon}/secret response into a flat
// map of connection values. It tolerates every shape kuso servers have emitted
// across versions, because a CLI routinely talks to an OLDER server than it was
// built against:
//
//   - wrapped, string values:  {"values": {"DATABASE_URL": "postgres://…"}}
//   - flat, string values:     {"DATABASE_URL": "postgres://…"}
//   - wrapped/flat, OBJECT values (older servers that mirror the env-list shape):
//     {"values": {"DATABASE_URL": {"value": "…", "type": "secret"}}}
//
// The original code only handled the two string-valued shapes and decoded into
// map[string]string, so an object-valued secret blew up with "cannot unmarshal
// object into Go value of type string". We now decode into `any` and coerce,
// pulling a nested `value`/`val`/`url` field out of object-shaped entries.
func decodeAddonSecret(body []byte) (map[string]string, error) {
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, err
	}
	// Unwrap a {"values": {...}} envelope if present and itself an object.
	raw := top
	if v, ok := top["values"]; ok {
		if m, ok := v.(map[string]any); ok {
			raw = m
		}
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := coerceSecretValue(v); ok {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no usable connection values in addon secret")
	}
	return out, nil
}

// coerceSecretValue turns a secret entry into a plain string. Strings pass
// through; object-shaped entries ({"value": "…"} and common aliases) are
// unwrapped. Returns ok=false for shapes that carry no usable scalar.
func coerceSecretValue(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case map[string]any:
		for _, key := range []string{"value", "val", "url", "dsn"} {
			if s, ok := t[key].(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

// localDSNFromSecret returns (kindHint, dsn) — a rewritten connection
// string that points at localhost:port instead of the in-cluster
// service. kindHint is a best-effort label used to pick a client tool.
func localDSNFromSecret(s map[string]string, localPort int) (string, string) {
	// DATABASE_URL is emitted by postgres, and as an alias by the mongodb
	// and mysql charts too, so its scheme (not the key) picks the kind.
	// REDIS_URL is redis; MONGO_URL / MONGODB_URI are mongo.
	if v := s["DATABASE_URL"]; v != "" {
		return kindFromScheme(v), rewriteDSNHost(v, "127.0.0.1", localPort)
	}
	if v := s["REDIS_URL"]; v != "" {
		return "redis", rewriteDSNHost(v, "127.0.0.1", localPort)
	}
	for _, key := range []string{"MONGO_URL", "MONGODB_URI"} {
		if v := s[key]; v != "" {
			return "mongo", rewriteDSNHost(v, "127.0.0.1", localPort)
		}
	}
	// ClickHouse. The addon's Service lists the HTTP port (8123) first, and
	// the server port-forwards Service.Ports[0] — so the tunnel carries the
	// HTTP interface, and CLICKHOUSE_URL (http://…:8123/db) is the DSN that
	// works over it. CLICKHOUSE_NATIVE_URL (native 9000) would NOT work over
	// this tunnel; prefer the HTTP form. Any HTTP client (curl, clickhouse
	// HTTP drivers) can use it directly.
	if v := s["CLICKHOUSE_URL"]; v != "" {
		return "clickhouse", rewriteDSNHost(v, "127.0.0.1", localPort)
	}
	return "", ""
}

func kindFromScheme(dsn string) string {
	scheme, _, _ := strings.Cut(dsn, "://")
	switch strings.ToLower(scheme) {
	case "mongodb", "mongodb+srv":
		return "mongo"
	case "mysql", "mariadb":
		return "mysql"
	default:
		return "postgres"
	}
}

// rewriteDSNHost replaces the host:port in a URL-style DSN with the
// localhost-rewritten pair. Leaves user:password / database / query
// string intact.
func rewriteDSNHost(dsn, host string, port int) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return ""
	}
	u.Host = fmt.Sprintf("%s:%d", host, port)
	return u.String()
}

// clientForKind picks the local CLI tool to exec for a given kind.
func clientForKind(kind string) string {
	switch kind {
	case "postgres":
		return "psql"
	case "redis":
		return "redis-cli"
	case "mongo":
		return "mongosh"
	default:
		return ""
	}
}

// runClientFor execs the matching client tool against the rewritten
// DSN. Inherits stdio so the user gets an interactive session.
func runClientFor(kind, dsn string) error {
	// ClickHouse: the tunnel carries the HTTP interface (8123), not the
	// native protocol clickhouse-client speaks, so we run a tiny built-in
	// HTTP query loop instead of exec-ing a native client. No external tool
	// required — POST each SQL statement to the HTTP endpoint.
	if kind == "clickhouse" {
		return runClickHouseHTTP(dsn)
	}
	tool := clientForKind(kind)
	if tool == "" {
		return fmt.Errorf("no built-in client for kind %q — use the DSN above with your own tool", kind)
	}
	if _, err := exec.LookPath(tool); err != nil {
		return fmt.Errorf("%s not on PATH — install it or run without --exec to copy the DSN", tool)
	}
	cmd := exec.Command(tool, dsn)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// runClickHouseHTTP runs a minimal ClickHouse shell over the HTTP tunnel.
// The DSN is http://user:pass@127.0.0.1:PORT/db. It reads SQL statements
// from stdin (one per line, or the whole of a piped/heredoc'd body) and
// POSTs each to the ClickHouse HTTP endpoint, streaming the response. This
// is enough to run migrations/DDL and ad-hoc queries without a native
// clickhouse-client on PATH.
func runClickHouseHTTP(dsn string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return fmt.Errorf("parse clickhouse DSN: %w", err)
	}
	user := u.User.Username()
	pass, _ := u.User.Password()
	db := strings.TrimPrefix(u.Path, "/")
	base := (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()

	run := func(sql string) error {
		sql = strings.TrimSpace(sql)
		if sql == "" {
			return nil
		}
		q := url.Values{}
		if db != "" {
			q.Set("database", db)
		}
		req, err := http.NewRequest(http.MethodPost, base+"/?"+q.Encode(), strings.NewReader(sql))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "text/plain")
		if user != "" {
			req.Header.Set("X-ClickHouse-User", user)
		}
		if pass != "" {
			req.Header.Set("X-ClickHouse-Key", pass)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("clickhouse: %s", strings.TrimSpace(string(body)))
		}
		if len(body) > 0 {
			os.Stdout.Write(body)
			if body[len(body)-1] != '\n' {
				fmt.Println()
			}
		}
		return nil
	}

	// Read all of stdin. If it's a TTY the user types statements terminated
	// by a blank line or EOF; if it's piped/heredoc we get the whole body.
	fmt.Fprintln(os.Stderr, "[kuso] clickhouse HTTP shell — send SQL on stdin (Ctrl-D to end). Statements split on ';'.")
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	for _, stmt := range strings.Split(string(data), ";") {
		if err := run(stmt); err != nil {
			return err
		}
	}
	return nil
}

// waitListening dials the local port repeatedly until it accepts a
// connection — a short bounded wait for the listener to come up.
// 50 × 20ms = 1s — plenty for an in-process listener.
//
// `net.JoinHostPort` over `fmt.Sprintf("%s:%d", ...)` because the
// host can be an IPv6 literal ("::1", "fd00::1") and the printf form
// produces `::1:5432` which is a single ambiguous address, not host
// + port. JoinHostPort wraps IPv6 literals in brackets correctly.
func waitListening(host string, port int) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	for i := 0; i < 50; i++ {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("tunnel listener didn't come up in time")
}
