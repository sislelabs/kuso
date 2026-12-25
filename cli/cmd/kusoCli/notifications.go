package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// notificationsGetOutput backs `kuso notifications get -o`. Separate
// from the shared outputFormat for the same reason as logsSearchOutput.
var notificationsGetOutput string

// `kuso notifications` — CRUD for Discord / webhook / Slack notification
// channels. Feature-parity with the web UI at /settings/notifications.
//
//   kuso notifications list [-o json]
//   kuso notifications get <id> [-o json]
//   kuso notifications create discord --name disco --url https://… \
//       --events build.failed,pod.crashed --mention here --mention-on build.failed
//   kuso notifications create webhook --name ci-hook --url https://… \
//       --secret abc123 --events build.succeeded
//   kuso notifications update <id> [...same flags as create...]
//   kuso notifications delete <id>
//   kuso notifications test   <id>
//   kuso notifications enable <id>
//   kuso notifications disable <id>
//   kuso notifications event-types [-o json]

var notificationsCmd = &cobra.Command{
	Use:     "notifications",
	Aliases: []string{"notification", "notify", "notif"},
	Short:   "Manage notification channels (Discord, Slack, Mattermost, Telegram, Pushover, email, webhook)",
	Long: `Manage notification channels.

kuso can send to Discord, Slack, Mattermost, Telegram, Pushover, email and
generic webhooks. discord, webhook, slack and mattermost channels take their
settings from flags. telegram, pushover and email need --config-file with
the channel's keys:

  telegram  {"botToken": "...", "chatId": "..."}
  pushover  {"token": "...", "user": "..."}
  email     {"host": "...", "port": "587", "from": "...", "to": "...",
             "username": "...", "password": "..."}
            from may carry a name ("kuso <kuso@example.com>"); to takes
            several addresses, separated by commas

--mention (discord only) pings on matching events: here, everyone,
role:<id> or none. Without --mention-on it applies to every event;
with it, only to the listed events.

A channel with an --events list and no --pipelines also gets the critical
alerts (platform or ingress down, a regressed production deploy, a refused
update or deploy; 'event-types' marks them). --critical-alerts=false turns
that off. The event that ends a listed problem is always sent.`,
}

var notificationsListCmd = &cobra.Command{
	Use:     "list",
	Args:    cobra.NoArgs,
	Aliases: []string{"ls"},
	Short:   "List notification channels",
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListNotifications()
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		items, err := unwrapNotifications(resp.Body())
		if err != nil {
			return err
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"ID", "NAME", "TYPE", "ENABLED", "EVENTS"})
			for _, n := range items {
				ev, _ := n["events"].([]any)
				evs := make([]string, 0, len(ev))
				for _, e := range ev {
					if s, ok := e.(string); ok {
						evs = append(evs, s)
					}
				}
				t.Append([]string{
					asString(n["id"]),
					asString(n["name"]),
					asString(n["type"]),
					fmt.Sprintf("%v", n["enabled"]),
					strings.Join(evs, ","),
				})
			}
			t.Render()
			return nil
		}
	},
}

var notificationsGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Show one notification channel (full config; --output json for machine-readable)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.GetNotification(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		one, err := unwrapNotification(resp.Body())
		if err != nil {
			return err
		}
		// Redact webhook URLs and secrets in every format so a piped
		// -o json doesn't leak them into logs. Pass --reveal to show.
		if !notifReveal {
			if cfg, ok := one["config"].(map[string]any); ok {
				if u, _ := cfg["url"].(string); u != "" {
					cfg["url"] = redactURL(u)
				}
				if s, _ := cfg["secret"].(string); s != "" {
					cfg["secret"] = "***"
				}
			}
		}
		if notificationsGetOutput == "json" {
			return jsonOut(one)
		}
		buf, _ := json.MarshalIndent(one, "", "  ")
		fmt.Println(string(buf))
		return nil
	},
}

// flag state shared by create + update.
var (
	notifName       string
	notifURL        string
	notifSecret     string
	notifChannel    string // slack only
	notifEvents     []string
	notifPipelines  []string
	notifEnabled    bool
	notifMention    string   // discord mention: "here", "everyone", "role:<id>", "none"
	notifMentionOn  []string // events the mention applies to; empty = every event
	notifReveal     bool     // get: show webhook URL/secret in plaintext
	notifEditConfig string   // update: replace config from JSON file or '-' for stdin
	notifCritical   bool     // send critical alerts to a channel with an event list too
)

var notificationsCreateCmd = &cobra.Command{
	Use:     "create <type>",
	Aliases: []string{"add"},
	Short:   "Create a notification channel (type: discord, webhook, slack, mattermost, telegram, pushover, email)",
	Args:    cobra.ExactArgs(1),
	Example: `  kuso notifications create discord --name disco --url 'https://discord.com/api/webhooks/…' \
    --events build.succeeded,build.failed,pod.crashed,addon.crashed \
    --mention here --mention-on build.failed,pod.crashed
  kuso notifications create webhook --name ci-hook --url 'https://ci.example/hook' --secret topsecret
  kuso notifications create telegram --name tg --config-file telegram.json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		typ := strings.ToLower(args[0])
		body, err := buildNotifBody(typ)
		if err != nil {
			return err
		}
		resp, err := api.CreateNotification(body)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		one, err := unwrapNotification(resp.Body())
		if err != nil {
			return err
		}
		fmt.Printf("notification %q created (id=%s)\n", asString(one["name"]), asString(one["id"]))
		return nil
	},
}

var notificationsUpdateCmd = &cobra.Command{
	Use:   "update <id>",
	Short: "Update an existing notification channel (only the flags you pass are changed)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Pull existing so unspecified flags retain their value.
		resp, err := api.GetNotification(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		existing, err := unwrapNotification(resp.Body())
		if err != nil {
			return err
		}
		body := kusoApi.NotificationBody{
			Name:    asString(existing["name"]),
			Enabled: asBool(existing["enabled"]),
			Type:    asString(existing["type"]),
		}
		if pp, ok := existing["pipelines"].([]any); ok {
			for _, x := range pp {
				if s, ok := x.(string); ok {
					body.Pipelines = append(body.Pipelines, s)
				}
			}
		}
		if ee, ok := existing["events"].([]any); ok {
			for _, x := range ee {
				if s, ok := x.(string); ok {
					body.Events = append(body.Events, s)
				}
			}
		}
		if cfg, ok := existing["config"].(map[string]any); ok {
			body.Config = cfg
		} else {
			body.Config = map[string]any{}
		}
		// Apply flag overrides.
		if cmd.Flags().Changed("name") {
			body.Name = notifName
		}
		if cmd.Flags().Changed("enabled") {
			body.Enabled = notifEnabled
		}
		if cmd.Flags().Changed("events") {
			body.Events = notifEvents
		}
		if cmd.Flags().Changed("pipelines") {
			body.Pipelines = notifPipelines
		}
		if cmd.Flags().Changed("url") {
			body.Config["url"] = notifURL
		}
		if cmd.Flags().Changed("secret") {
			body.Config["secret"] = notifSecret
		}
		if cmd.Flags().Changed("channel") {
			body.Config["channel"] = notifChannel
		}
		if notifEditConfig != "" {
			cfg, err := loadConfigFile(notifEditConfig)
			if err != nil {
				return err
			}
			body.Config = cfg
		}
		if cmd.Flags().Changed("critical-alerts") {
			// The server keeps config keys an update leaves out; null deletes.
			body.Config["skipCritical"] = nil
			if !notifCritical {
				body.Config["skipCritical"] = true
			}
		}
		if cmd.Flags().Changed("mention") || cmd.Flags().Changed("mention-on") {
			if err := applyMentionFlags(body.Config, notifMention, notifMentionOn); err != nil {
				return err
			}
		}
		resp2, err := api.UpdateNotification(args[0], body)
		if err := checkRespErr(resp2, err); err != nil {
			return err
		}
		fmt.Printf("notification %s updated\n", args[0])
		return nil
	},
}

var notificationsDeleteYes bool

var notificationsDeleteCmd = &cobra.Command{
	Use:     "delete <id>",
	Aliases: []string{"rm"},
	Short:   "Delete a notification channel",
	Long: "Delete a notification channel.\n\n" +
		"Events stop delivering to it immediately and the channel config\n" +
		"(webhook URL, secret, event filters) is not recoverable. To pause\n" +
		"delivery but keep the config, use 'kuso notifications disable'.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(notificationsDeleteYes,
			fmt.Sprintf("Delete notification channel %s? Events stop delivering immediately and its config is not recoverable.", args[0])); err != nil {
			return err
		}
		resp, err := api.DeleteNotification(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("notification %s deleted\n", args[0])
		return nil
	},
}

var notificationsTestCmd = &cobra.Command{
	Use:   "test <id>",
	Short: "Send a synthetic test event so you can verify the channel works",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.TestNotification(args[0])
		if err != nil {
			return err
		}
		if resp.StatusCode() >= 300 {
			// Server now returns useful error text (502 with the
			// upstream Discord/webhook body) — surface it.
			return fmt.Errorf("test failed: %w", checkRespErr(resp, nil))
		}
		fmt.Println("test sent.")
		return nil
	},
}

var notificationsEnableCmd = &cobra.Command{
	Use:   "enable <id>",
	Short: "Enable a notification channel",
	Args:  cobra.ExactArgs(1),
	RunE:  func(cmd *cobra.Command, args []string) error { return setEnabled(args[0], true) },
}

var notificationsDisableCmd = &cobra.Command{
	Use:   "disable <id>",
	Short: "Disable a notification channel without deleting it",
	Args:  cobra.ExactArgs(1),
	RunE:  func(cmd *cobra.Command, args []string) error { return setEnabled(args[0], false) },
}

// helpers ----------------------------------------------------------------

func setEnabled(id string, on bool) error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	resp, err := api.GetNotification(id)
	if err := checkRespErr(resp, err); err != nil {
		return err
	}
	one, err := unwrapNotification(resp.Body())
	if err != nil {
		return err
	}
	body := kusoApi.NotificationBody{
		Name:    asString(one["name"]),
		Enabled: on,
		Type:    asString(one["type"]),
	}
	if cfg, ok := one["config"].(map[string]any); ok {
		body.Config = cfg
	}
	if ee, ok := one["events"].([]any); ok {
		for _, x := range ee {
			if s, ok := x.(string); ok {
				body.Events = append(body.Events, s)
			}
		}
	}
	if pp, ok := one["pipelines"].([]any); ok {
		for _, x := range pp {
			if s, ok := x.(string); ok {
				body.Pipelines = append(body.Pipelines, s)
			}
		}
	}
	resp2, err := api.UpdateNotification(id, body)
	if err := checkRespErr(resp2, err); err != nil {
		return err
	}
	state := "enabled"
	if !on {
		state = "disabled"
	}
	fmt.Printf("notification %s %s\n", id, state)
	return nil
}

func buildNotifBody(typ string) (kusoApi.NotificationBody, error) {
	body := kusoApi.NotificationBody{
		Name:      notifName,
		Enabled:   notifEnabled,
		Type:      typ,
		Events:    notifEvents,
		Pipelines: notifPipelines,
		Config:    map[string]any{},
	}
	switch {
	case notifEditConfig != "":
		switch typ {
		case "discord", "webhook", "slack", "mattermost", "telegram", "pushover", "email":
		default:
			return body, fmt.Errorf("unknown type %q; expected discord, webhook, slack, mattermost, telegram, pushover or email", typ)
		}
		cfg, err := loadConfigFile(notifEditConfig)
		if err != nil {
			return body, err
		}
		body.Config = cfg
	case typ == "discord" || typ == "webhook" || typ == "mattermost":
		if notifURL == "" {
			return body, fmt.Errorf("--url is required for %s notifications", typ)
		}
		body.Config["url"] = notifURL
		if notifSecret != "" {
			body.Config["secret"] = notifSecret
		}
	case typ == "slack":
		if notifURL == "" || notifChannel == "" {
			return body, fmt.Errorf("--url and --channel are required for slack notifications")
		}
		body.Config["url"] = notifURL
		body.Config["channel"] = notifChannel
	case typ == "telegram" || typ == "pushover" || typ == "email":
		return body, fmt.Errorf("%s notifications need --config-file with the channel's keys (see 'kuso notifications --help')", typ)
	default:
		return body, fmt.Errorf("unknown type %q; expected discord, webhook, slack, mattermost, telegram, pushover or email", typ)
	}
	if notifMention != "" || len(notifMentionOn) > 0 {
		if err := applyMentionFlags(body.Config, notifMention, notifMentionOn); err != nil {
			return body, err
		}
	}
	if !notifCritical {
		body.Config["skipCritical"] = true
	}
	if body.Name == "" {
		return body, fmt.Errorf("--name is required")
	}
	return body, nil
}

// applyMentionFlags writes --mention/--mention-on into config.mentions, the
// {event: rule} map the server's notify.mentionFor and the web editor read.
// Existing per-event rules are kept unless the flags name the same event.
// The keys an older CLI wrote ("mention"/"mentionOn") were never read by
// the server, so they're dropped.
func applyMentionFlags(cfg map[string]any, mention string, on []string) error {
	if mention == "" {
		return fmt.Errorf("--mention-on needs --mention (here, everyone, role:<id> or none)")
	}
	rule, err := mentionRule(mention)
	if err != nil {
		return err
	}
	rules, _ := cfg["mentions"].(map[string]any)
	if rules == nil {
		rules = map[string]any{}
	}
	if len(on) == 0 {
		rules["*"] = rule
	} else {
		for _, ev := range on {
			if ev = strings.TrimSpace(ev); ev != "" {
				rules[ev] = rule
			}
		}
	}
	cfg["mentions"] = rules
	delete(cfg, "mention")
	delete(cfg, "mentionOn")
	return nil
}

// mentionRule maps the flag value to the stored rule format: "@here",
// "@everyone", "role:<id>" or "none". A bare numeric id is taken as a role.
func mentionRule(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch strings.TrimPrefix(v, "@") {
	case "here":
		return "@here", nil
	case "everyone":
		return "@everyone", nil
	case "none":
		return "none", nil
	}
	id := strings.TrimPrefix(v, "role:")
	if id != "" && strings.Trim(id, "0123456789") == "" {
		return "role:" + id, nil
	}
	return "", fmt.Errorf("invalid --mention %q: want here, everyone, role:<id> or none", v)
}

func unwrapNotifications(buf []byte) ([]map[string]any, error) {
	var env struct {
		Success bool             `json:"success"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(buf, &env); err != nil {
		return nil, fmt.Errorf("decode list: %w", err)
	}
	return env.Data, nil
}

func unwrapNotification(buf []byte) (map[string]any, error) {
	var env struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(buf, &env); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return env.Data, nil
}

func loadConfigFile(path string) (map[string]any, error) {
	var raw []byte
	var err error
	if path == "-" {
		raw, err = readAllStdin()
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	return out, nil
}

func readAllStdin() ([]byte, error) { return io.ReadAll(os.Stdin) }

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

// redactURL hides the trailing path segment (Discord webhook tokens
// always sit at the end of the URL).
func redactURL(u string) string {
	for i := len(u) - 1; i >= 0; i-- {
		if u[i] == '/' {
			return u[:i+1] + "***"
		}
	}
	return "***"
}

type notifEventType struct {
	Type           string `json:"type"`
	Label          string `json:"label"`
	Group          string `json:"group"`
	DefaultMention string `json:"defaultMention"`
	AlwaysSent     bool   `json:"alwaysSent,omitempty"`
	ClosedBy       string `json:"closedBy,omitempty"`
}

func fetchNotifEventTypes() ([]notifEventType, error) {
	resp, err := api.NotificationEventTypes()
	if err := checkRespErr(resp, err); err != nil {
		return nil, err
	}
	var out []notifEventType
	if err := json.Unmarshal(resp.Body(), &out); err != nil {
		return nil, fmt.Errorf("decode event types: %w", err)
	}
	return out, nil
}

var notificationsEventTypesOutput string

var notificationsEventTypesCmd = &cobra.Command{
	Use:   "event-types",
	Short: "List the event names a channel's --events and --mention-on accept",
	Long: `List every notification event kuso emits, with its group and the
mention a Discord channel uses for it by default (@here for events at error
severity). These are the values for --events and --mention-on.`,
	Example: `  kuso notifications event-types
  kuso notifications event-types -o json | jq -r '.[].type'`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		types, err := fetchNotifEventTypes()
		if err != nil {
			return fmt.Errorf("event types: %w", err)
		}
		switch notificationsEventTypesOutput {
		case "json":
			return jsonOut(types)
		case "table", "":
		default:
			return fmt.Errorf("unsupported output format %q", notificationsEventTypesOutput)
		}
		t := tablewriter.NewWriter(os.Stdout)
		t.SetHeader([]string{"TYPE", "GROUP", "LABEL", "DEFAULT MENTION", "CRITICAL"})
		for _, e := range types {
			critical := "-"
			if e.AlwaysSent {
				critical = "yes"
			}
			t.Append([]string{e.Type, e.Group, e.Label, dashIfEmpty(e.DefaultMention), critical})
		}
		t.Render()
		return nil
	},
}

// completeNotifEvents completes the comma-separated --events /
// --mention-on lists from the server's catalogue.
func completeNotifEvents(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if api == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	types, err := fetchNotifEventTypes()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	prefix := ""
	if i := strings.LastIndex(toComplete, ","); i >= 0 {
		prefix = toComplete[:i+1]
	}
	out := make([]string, 0, len(types))
	for _, e := range types {
		out = append(out, prefix+e.Type+"\t"+e.Label)
	}
	return out, cobra.ShellCompDirectiveNoFileComp | cobra.ShellCompDirectiveNoSpace
}

func init() {
	notificationsCmd.AddCommand(notificationsEventTypesCmd)
	notificationsEventTypesCmd.Flags().StringVarP(&notificationsEventTypesOutput, "output", "o", "table", "output format [table, json]")
}

func init() {
	rootCmd.AddCommand(notificationsCmd)
	notificationsCmd.AddCommand(notificationsListCmd)
	notificationsListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")

	notificationsCmd.AddCommand(notificationsGetCmd)
	notificationsGetCmd.Flags().StringVarP(&notificationsGetOutput, "output", "o", "pretty", "output format [pretty, json]")
	notificationsGetCmd.Flags().BoolVar(&notifReveal, "reveal", false, "show webhook URL and secret instead of redacting")

	for _, c := range []*cobra.Command{notificationsCreateCmd, notificationsUpdateCmd} {
		c.Flags().StringVar(&notifName, "name", "", "human-readable name")
		c.Flags().StringVar(&notifURL, "url", "", "webhook URL (discord / webhook / slack / mattermost)")
		c.Flags().StringVar(&notifSecret, "secret", "", "shared secret for HMAC (webhook only)")
		c.Flags().StringVar(&notifChannel, "channel", "", "slack channel (slack only)")
		c.Flags().StringSliceVar(&notifEvents, "events", nil, "comma-separated event whitelist (e.g. build.failed,pod.crashed). empty = all events")
		c.Flags().StringSliceVar(&notifPipelines, "pipelines", nil, "comma-separated project whitelist; empty = all projects")
		c.Flags().BoolVar(&notifEnabled, "enabled", true, "enable the channel")
		c.Flags().StringVar(&notifMention, "mention", "", "discord mention: 'here', 'everyone', 'role:<id>' or 'none'")
		c.Flags().StringSliceVar(&notifMentionOn, "mention-on", nil, "events the mention applies to; empty = every event")
		c.Flags().BoolVar(&notifCritical, "critical-alerts", true, "send critical alerts even when --events leaves them out (channels without --pipelines)")
		c.Flags().StringVar(&notifEditConfig, "config-file", "", "load config from JSON file (or - for stdin); overrides --url/--secret/etc, required for telegram/pushover/email")
	}
	notificationsCmd.AddCommand(notificationsCreateCmd)
	notificationsCmd.AddCommand(notificationsUpdateCmd)
	notificationsDeleteCmd.Flags().BoolVarP(&notificationsDeleteYes, "yes", "y", false, "skip the confirmation prompt")
	notificationsCmd.AddCommand(notificationsDeleteCmd)
	notificationsCmd.AddCommand(notificationsTestCmd)
	notificationsCmd.AddCommand(notificationsEnableCmd)
	notificationsCmd.AddCommand(notificationsDisableCmd)
}

// Registered after the init above that defines --events / --mention-on;
// init()s in one file run top to bottom.
func init() {
	for _, c := range []*cobra.Command{notificationsCreateCmd, notificationsUpdateCmd} {
		_ = c.RegisterFlagCompletionFunc("events", completeNotifEvents)
		_ = c.RegisterFlagCompletionFunc("mention-on", completeNotifEvents)
	}
}
