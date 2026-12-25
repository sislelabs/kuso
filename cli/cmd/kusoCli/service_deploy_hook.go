package kusoCli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

var (
	deployHookEnable  bool
	deployHookRotate  bool
	deployHookDisable bool
	deployHookSecret  bool
)

var serviceDeployHookCmd = &cobra.Command{
	Use:   "deploy-hook <project> <service>",
	Short: "Show or manage a service's deploy hook URL (deploy on push without a GitHub App)",
	Long: `A deploy hook is a secret URL that starts a build of one service. It needs
no GitHub App.

Use it in one of two ways:

  Repo webhook   paste the URL into the repo's webhook settings (GitHub:
                 Settings -> Webhooks, content type application/json, "Just
                 the push event"). kuso builds pushes to a branch one of the
                 service's environments deploys and ignores everything else.
                 GitLab, Gitea, Forgejo and Bitbucket push webhooks work the
                 same way.
  PR previews    GitLab, Gitea and Forgejo: also send merge request / pull
                 request events and set the webhook's secret token (GitLab)
                 or secret (Gitea, Forgejo) to the hook's webhook secret
                 (--secret prints it). With the project's previews on, each
                 request gets a preview, statuses and a comment, posted with
                 the service's stored repo token (needs API access, not a
                 deploy token).
  Branch envs    with the project's branch environments on, a push to a
                 matching branch gets its own environment, and deleting the
                 branch removes it, only when the webhook is signed with
                 the webhook secret. The URL alone never does either.
  CI or script   curl -X POST <url>            build the default branch
                 curl -X POST '<url>?ref=<40-char sha>'
  Prebuilt image curl -X POST '<url>?tag=v1.4.2&env=staging'
                 deploys that tag of a runtime=image service to one
                 environment (production without env). Only a tag of the
                 repository the environment already runs.

The URL is the credential: anyone who has it can start a build or deploy a
tag. --rotate replaces it and the old URL stops working.

With no flags, shows whether the hook is enabled and its URL, changing
nothing. --enable turns it on (keeping an existing URL) and prints the URL.
--secret prints the webhook secret instead of the URL; a hook enabled before
webhook secrets gets one with --enable --secret.`,
	Example: `  kuso service deploy-hook shop api
  kuso service deploy-hook shop api --enable
  kuso service deploy-hook shop api --secret
  kuso service deploy-hook shop api --rotate
  kuso service deploy-hook shop api --disable`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if deployHookDisable && (deployHookRotate || deployHookEnable) {
			return fmt.Errorf("--disable can't be combined with --enable / --rotate")
		}
		project, service := args[0], args[1]
		if !deployHookEnable && !deployHookRotate && !deployHookDisable {
			resp, err := api.GetDeployHook(project, service)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("get deploy hook: %w", err)
			}
			var out struct {
				Enabled       bool   `json:"enabled"`
				URL           string `json:"url"`
				WebhookSecret string `json:"webhookSecret"`
			}
			if err := json.Unmarshal(resp.Body(), &out); err != nil {
				return fmt.Errorf("unexpected deploy hook response")
			}
			if !out.Enabled {
				fmt.Fprintf(cmd.ErrOrStderr(), "deploy hook for %s/%s is disabled; turn it on with: kuso service deploy-hook %s %s --enable\n", project, service, project, service)
				return nil
			}
			if out.URL == "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "deploy hook for %s/%s is enabled; it deploys to production, so only a project admin of %s sees its URL\n", project, service, project)
				return nil
			}
			return printDeployHook(cmd, project, service, out.URL, out.WebhookSecret)
		}
		if deployHookDisable {
			resp, err := api.DeleteDeployHook(project, service)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("disable deploy hook: %w", err)
			}
			fmt.Printf("deploy hook for %s/%s disabled\n", project, service)
			return nil
		}
		resp, err := api.EnableDeployHook(project, service, deployHookRotate)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("enable deploy hook: %w", err)
		}
		var out struct {
			URL           string `json:"url"`
			WebhookSecret string `json:"webhookSecret"`
		}
		if err := json.Unmarshal(resp.Body(), &out); err != nil || out.URL == "" {
			return fmt.Errorf("unexpected deploy hook response")
		}
		if deployHookRotate {
			fmt.Fprintln(cmd.ErrOrStderr(), "rotated: the previous URL and webhook secret no longer work")
		}
		return printDeployHook(cmd, project, service, out.URL, out.WebhookSecret)
	},
}

// printDeployHook prints the URL, or with --secret the webhook secret.
func printDeployHook(cmd *cobra.Command, project, service, url, secret string) error {
	if !deployHookSecret {
		fmt.Println(url)
		return nil
	}
	if secret == "" {
		return fmt.Errorf("deploy hook for %s/%s has no webhook secret yet; make one with: kuso service deploy-hook %s %s --enable --secret", project, service, project, service)
	}
	fmt.Println(secret)
	return nil
}

func init() {
	serviceDeployHookCmd.Flags().BoolVar(&deployHookEnable, "enable", false, "turn the hook on (keeps an existing URL) and print the URL")
	serviceDeployHookCmd.Flags().BoolVar(&deployHookRotate, "rotate", false, "replace the URL; the old one stops working")
	serviceDeployHookCmd.Flags().BoolVar(&deployHookDisable, "disable", false, "turn the hook off")
	serviceDeployHookCmd.Flags().BoolVar(&deployHookSecret, "secret", false, "print the webhook secret (set it as the repo webhook's secret) instead of the URL")
	projectServiceCmd.AddCommand(serviceDeployHookCmd)
	serviceCmd.AddCommand(aliasOf(serviceDeployHookCmd))
}
