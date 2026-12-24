package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var requestsFlags struct {
	status, method, path, env, since, until, output string
	min, max                                        time.Duration
	limit                                           int
	before                                          int64
}

var requestsCmd = &cobra.Command{
	Use:   "requests <project> [service]",
	Short: "Show the HTTP requests a service answered (errors, slow ones and a sample of the rest)",
	Long: `Show the HTTP requests recorded at the ingress, oldest first.

Every error (4xx, 5xx) and every slow request is recorded, plus one in ten
of the rest (marked "sampled"), so this is a record of what went wrong and
not a traffic count; 'kuso service metrics' counts every request. Paths are stored
without query string.

It needs Traefik's access log, which is opt-in: see https://github.com/sislelabs/kuso/blob/main/docs/REQUEST_LOG.md.`,
	Example: `  kuso requests shop api --status 5xx --since 1h
  kuso requests shop api --path /checkout --method POST --min 500ms
  kuso requests shop --status 404,500-504 -o json`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		f := requestsFlags
		if f.output != "table" && f.output != "json" {
			return fmt.Errorf("unknown output format %q: use table or json", f.output)
		}
		params := map[string]string{"status": f.status, "method": f.method, "path": f.path, "env": f.env, "limit": strconv.Itoa(f.limit)}
		for key, v := range map[string]string{"since": f.since, "until": f.until} {
			if v == "" {
				continue
			}
			t, err := parseSinceFlag(v)
			if err != nil {
				return err
			}
			params[key] = t.UTC().Format(time.RFC3339)
		}
		if f.min > 0 {
			params["minMs"] = strconv.FormatInt(f.min.Milliseconds(), 10)
		}
		if f.max > 0 {
			params["maxMs"] = strconv.FormatInt(f.max.Milliseconds(), 10)
		}
		if f.before > 0 {
			params["beforeId"] = strconv.FormatInt(f.before, 10)
		}
		service := ""
		if len(args) == 2 {
			service = args[1]
		}
		resp, err := api.Requests(args[0], service, params)
		if err != nil {
			return err
		}
		if resp.StatusCode() >= 300 {
			return errors.New(apiErrorMessage(resp.StatusCode(), string(resp.Body())))
		}
		if f.output == "json" {
			fmt.Println(string(resp.Body()))
			return nil
		}
		var out requestsResponse
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		if note := out.collectionNote(); note != "" {
			fmt.Fprintln(os.Stderr, note)
		}
		for i := len(out.Requests) - 1; i >= 0; i-- {
			fmt.Println(out.Requests[i].line(service == ""))
		}
		if len(out.Requests) == 0 {
			emptyList(os.Stderr, "no matching requests")
		}
		if out.NextBeforeID > 0 {
			fmt.Fprintf(os.Stderr, "older requests: add --before %d\n", out.NextBeforeID)
		}
		return nil
	},
}

type requestsResponse struct {
	Requests     []requestRow `json:"requests"`
	NextBeforeID int64        `json:"nextBeforeId"`
	Collection   *struct {
		Enabled     bool   `json:"enabled"`
		Reason      string `json:"reason"`
		ErrorsOnly  bool   `json:"errorsOnly"`
		SampleEvery int    `json:"sampleEvery"`
	} `json:"collection"`
}

type requestRow struct {
	Ts         time.Time `json:"ts"`
	Service    string    `json:"service"`
	Env        string    `json:"env"`
	Host       string    `json:"host"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMs int64     `json:"durationMs"`
	Sampled    bool      `json:"sampled"`
}

func (r requestRow) line(withService bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %d  %7s  %-6s %s%s", r.Ts.UTC().Format(time.RFC3339), r.Status, time.Duration(r.DurationMs)*time.Millisecond, r.Method, r.Host, r.Path)
	if withService {
		fmt.Fprintf(&b, "  [%s]", r.Service)
	}
	if r.Env != "" && r.Env != "production" {
		fmt.Fprintf(&b, "  env=%s", r.Env)
	}
	if r.Sampled {
		b.WriteString("  sampled")
	}
	return b.String()
}

// collectionNote explains a list that is empty or partial by design.
func (o requestsResponse) collectionNote() string {
	c := o.Collection
	switch {
	case c == nil:
		return ""
	case c.Enabled && c.ErrorsOnly:
		return "Traefik logs only errors and slow requests, so successful ones are not recorded"
	case c.Enabled:
		return ""
	case c.Reason == "disabled":
		return "request recording is off on this instance (KUSO_REQUEST_LOG=off)"
	case c.Reason == "access-log-off":
		return "no new requests are recorded: Traefik's access log is off. Turn it on with https://github.com/sislelabs/kuso/blob/main/docs/REQUEST_LOG.md"
	default:
		return "could not tell whether requests are being recorded on this instance"
	}
}

func init() {
	f := &requestsFlags
	fl := requestsCmd.Flags()
	fl.StringVar(&f.status, "status", "", "status codes: 500, 5xx, 400-404, or a comma list")
	fl.StringVar(&f.method, "method", "", "HTTP method")
	fl.StringVar(&f.path, "path", "", "paths containing this text")
	fl.DurationVar(&f.min, "min", 0, "at least this long (500ms, 2s)")
	fl.DurationVar(&f.max, "max", 0, "at most this long")
	fl.StringVar(&f.env, "env", "", "environment (default: all)")
	fl.StringVar(&f.since, "since", "24h", "how far back (30m, 24h, 7d) or a timestamp")
	fl.StringVar(&f.until, "until", "", "only before this time")
	fl.IntVar(&f.limit, "limit", 100, "how many requests")
	fl.Int64Var(&f.before, "before", 0, "only requests older than this id (from the previous page)")
	fl.StringVarP(&f.output, "output", "o", "table", "output format [table, json]")
	rootCmd.AddCommand(requestsCmd)
}
