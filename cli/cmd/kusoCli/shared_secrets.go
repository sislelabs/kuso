package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso shared-secret` — project-level env vars that services opt into
// per key (`kuso env share`). Use case: cross-service integrations like
// Resend, Postmark, Stripe — set once, share with the services that
// need it.
//
//   kuso shared-secret list <project>
//   kuso shared-secret set <project> <KEY>=<VALUE>
//   kuso shared-secret unset <project> <KEY>

var sharedSecretForceFlag bool

// shadowedResp captures the server's 409 body for a shadow conflict:
//
//	{"error": "...", "code": "shadowed", "key": "FOO", "scope": "service",
//	 "services": ["api","bot"]}
//
// scope tells us which write was attempted ("shared" = user is writing a
// shared key that one or more services already shadow; "service" = user
// is writing a service key that shared already holds). services is only
// populated for scope=shared.
type shadowedResp struct {
	Code     string   `json:"code"`
	Key      string   `json:"key"`
	Scope    string   `json:"scope"`
	Services []string `json:"services"`
	Error    string   `json:"error"`
}

// parseShadowed returns a non-nil shadowedResp iff the response body
// contains code:"shadowed". Used by both `secret set` and `shared-secret
// set` to render a helpful "unset the override or pass --force" message
// instead of just dumping the raw 409 body at the user.
func parseShadowed(body []byte) *shadowedResp {
	var s shadowedResp
	if err := json.Unmarshal(body, &s); err != nil {
		return nil
	}
	if s.Code != "shadowed" {
		return nil
	}
	return &s
}

var sharedSecretCmd = &cobra.Command{
	Use:     "shared-secret",
	Aliases: []string{"shared-secrets", "ssec"},
	Short:   "Manage project-level shared secrets (env vars services subscribe to per key)",
}

var sharedSecretListCmd = &cobra.Command{
	Use:     "list <project>",
	Aliases: []string{"ls"},
	Short:   "List shared secret keys (values are write-only and never returned)",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListSharedSecrets(args[0])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(body.Keys)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"KEY"})
			for _, k := range body.Keys {
				t.Append([]string{k})
			}
			t.Render()
			return nil
		}
	},
}

var sharedSecretSetCmd = &cobra.Command{
	Use:   "set <project> <KEY=VALUE|KEY=-|KEY>",
	Short: "Upsert a shared secret",
	Long: `Upsert a project-shared secret. KEY=- reads the value from stdin and
KEY --from-file <path> reads it from a file, which keeps it out of shell
history and the process list.`,
	Args: cobra.ExactArgs(2),
	Example: `  kuso shared-secret set myproj RESEND_API_KEY=re_abc123
  pbpaste | kuso shared-secret set myproj STRIPE_SECRET_KEY=-
  kuso shared-secret set myproj GCP_SA_JSON --from-file ./sa.json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Splits on the FIRST = so values containing = work (e.g.
		// base64-encoded keys like "AKIA…====").
		key, value, err := splitSecretKV(args[1], sharedSecretSetFromFile)
		if err != nil {
			return err
		}
		req := kusoApi.SetSharedSecretRequest{Key: key, Value: value, Force: sharedSecretForceFlag}
		resp, err := api.SetSharedSecret(args[0], req)
		if err != nil {
			return err
		}
		if resp.StatusCode() == 409 {
			if s := parseShadowed(resp.Body()); s != nil {
				// Shared writes are shadowed by service-scoped Secrets with
				// the same key — kube's envFrom evaluates sources in order
				// and the chart mounts service-scoped after shared, so the
				// service value wins. Without this warning the user sets
				// shared, rolls pods, and is baffled when the old value
				// is still in effect.
				return fmt.Errorf(
					"%s is already set as a service-scoped secret on: %s\n"+
						"\nservice-scoped values override shared at pod start, so the shared write\n"+
						"would have no effect. fix one of:\n"+
						"  • unset the override:  kuso secret unset %s <service> %s\n"+
						"  • or force the write:  kuso shared-secret set %s %s=… --force\n",
					s.Key, strings.Join(s.Services, ", "),
					args[0], s.Key,
					args[0], s.Key,
				)
			}
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		// Surface the rollout count so the user knows the change
		// actually reached the running pods. Previously this just
		// printed "set X on Y" — leaving the user to discover the
		// hard way that kube's envFrom is evaluated at pod-start,
		// not on Secret update, so existing pods were still holding
		// the old value.
		var body struct {
			Rolled      int       `json:"rolled"`
			Resynced    int       `json:"resynced"`
			Subscribers *[]string `json:"subscribers"`
		}
		_ = json.Unmarshal(resp.Body(), &body)
		var subs []string
		if body.Subscribers != nil {
			subs = append([]string{}, *body.Subscribers...)
		}
		fmt.Println(setMsg(args[0], req.Key, body.Rolled, body.Resynced, subs))
		return nil
	},
}

var sharedSecretUnsetYes bool

var sharedSecretUnsetCmd = &cobra.Command{
	Use:     "unset <project> <KEY>",
	Aliases: []string{"rm", "delete"},
	Short:   "Remove a shared secret",
	Long: "Remove a shared secret.\n\n" +
		"Every subscribed service's pods roll, and the value is NOT\n" +
		"recoverable from kuso once unset — re-add it from your own records.",
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(sharedSecretUnsetYes,
			fmt.Sprintf("Unset shared secret %s on %s? Every subscribed service's pods will roll and the value is not recoverable.",
				args[1], args[0])); err != nil {
			return err
		}
		resp, err := api.UnsetSharedSecret(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Rolled       int  `json:"rolled"`
			Unsubscribed int  `json:"unsubscribed"`
			Missing      bool `json:"missing"`
		}
		_ = json.Unmarshal(resp.Body(), &body)
		if body.Missing {
			return fmt.Errorf("%s has no shared secret %s", args[0], args[1])
		}
		fmt.Printf("unset %s on %s — %s\n", args[1], args[0], unsetMsg(body.Rolled, body.Unsubscribed))
		return nil
	},
}

// rolloutMsg formats the number of envs the server rolled into a
// short human phrase for CLI output. Plural rules in English are
// just plural enough that switching on the count reads cleanest.
//
// Shared between `secret set` and `shared-secret set` since both
// surface the rollout count the same way.
// unsetMsg covers both ways a key reaches pods: services subscribed to it
// by name (re-propagated + restarted) and envs mounting the whole Secret
// (rolled). Saying only "no running envs to roll" when three services were
// just restarted reads as if nothing happened.
func unsetMsg(rolled, unsubscribed int) string {
	var parts []string
	if unsubscribed > 0 {
		parts = append(parts, fmt.Sprintf("removed from %s (restarted)", plural(unsubscribed, "service")))
	}
	if rolled > 0 {
		parts = append(parts, fmt.Sprintf("rolled %s", plural(rolled, "env")))
	}
	if len(parts) == 0 {
		return "nothing was using it"
	}
	return strings.Join(parts, ", ")
}

// setMsg reports who a shared-secret write reaches. subscribers is nil when
// the server predates reporting them (only the roll count is known) and
// empty when no service subscribes — services default to inheriting no
// shared keys, so a fresh key reaches nobody until it is shared.
func setMsg(project, key string, rolled, resynced int, subscribers []string) string {
	prefix := fmt.Sprintf("set %s on %s — ", key, project)
	switch {
	case subscribers == nil:
		return prefix + rolloutMsg(rolled)
	case len(subscribers) == 0:
		return prefix + fmt.Sprintf("no service subscribes to %s, so no pod receives it; subscribe one with: kuso env share %s <service> %s", key, project, key)
	}
	// Resynced subscribers were re-propagated and restarted; saying "no
	// running envs to roll" beside them read as if nothing happened.
	effect := rolloutMsg(rolled)
	if resynced > 0 {
		effect = "restarted " + plural(resynced, "subscribing service")
		if rolled > 0 {
			effect = rolloutMsg(rolled) + ", " + effect
		}
	}
	return prefix + fmt.Sprintf("%s (%s), %s", plural(len(subscribers), "subscribing service"), strings.Join(subscribers, ", "), effect)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func rolloutMsg(rolled int) string {
	switch rolled {
	case 0:
		return "no running envs to roll"
	case 1:
		return "rolled 1 env"
	default:
		return fmt.Sprintf("rolled %d envs", rolled)
	}
}

func init() {
	rootCmd.AddCommand(sharedSecretCmd)
	sharedSecretCmd.AddCommand(sharedSecretListCmd)
	sharedSecretListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	sharedSecretCmd.AddCommand(sharedSecretSetCmd)
	sharedSecretSetCmd.Flags().StringVar(&sharedSecretSetFromFile, "from-file", "", "read the value from this `path`")
	sharedSecretSetCmd.Flags().BoolVar(&sharedSecretForceFlag, "force", false, "override the shadow check (set even if a service-scoped secret with the same key exists)")
	sharedSecretUnsetCmd.Flags().BoolVarP(&sharedSecretUnsetYes, "yes", "y", false, "skip the confirmation prompt")
	sharedSecretCmd.AddCommand(sharedSecretUnsetCmd)
}
