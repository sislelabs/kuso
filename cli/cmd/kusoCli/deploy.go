package kusoCli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/go-resty/resty/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"kuso/pkg/kusoApi"
)

// Image deploys to one environment:
//
//	kuso deploy image <project> <service> --env staging --tag v2
//	kuso promote <project> <service> --from staging [--to production]

var (
	deployImageEnv       string
	deployImageTag       string
	deployImageRepo      string
	deployImageFollow    bool
	deployImageSkipCheck bool
	deployImageYes       bool
	deployImageOutput    string

	promoteFrom   string
	promoteTo     string
	promoteForce  bool
	promoteYes    bool
	promoteOutput string
)

var deployCmd = &cobra.Command{
	Use:   "deploy",
	Short: "Deploy a prebuilt image to one environment",
}

var deployImageCmd = &cobra.Command{
	Use:   "image <project> <service>",
	Short: "Deploy one tag of a runtime=image service to one environment",
	Long: `Deploy a tag to one environment of a runtime=image service and leave the
others alone. The tag's digest is looked up and pinned, so pushing the same tag
again and deploying it again is a new deploy. A release hook runs first.

A non-production environment deployed this way keeps its image: a later
service-wide change ('kuso service set --image-tag') passes it by.
--follow-service puts it back. Deploying to production also moves the
service's own image.

A deploy-level API token may do this, and one limited to an environment may do
it there. Another repository than the environment runs needs the project admin
role.`,
	Example: `  kuso deploy image shop web --tag v1.4.2 --wait
  kuso deploy image shop web --env staging --tag v1.4.2 --wait
  kuso deploy image shop web --env staging --tag v1.4.2@sha256:…
  kuso promote shop web --from staging --wait
  kuso deploy image shop web --env staging --follow-service`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if deployImageFollow {
			if deployImageTag != "" || deployImageRepo != "" {
				return fmt.Errorf("--follow-service can't be combined with --tag or --image-repo")
			}
			if err := confirmDestructive(deployImageYes, fmt.Sprintf(
				"Put %s/%s (%s) back on the service's image? Its pods restart on that image.", args[0], displayService(args[1]), deployImageEnv)); err != nil {
				return err
			}
			return printDeployed(args[0], "deployed", deployImageOutput)(api.FollowServiceImage(args[0], args[1], deployImageEnv))
		}
		return deployEnvImage(args[0], args[1], deployImageEnv, deployImageRepo, deployImageTag, deployImageSkipCheck, deployImageOutput)
	},
}

func deployEnvImage(project, service, env, repo, tag string, skipCheck bool, output string) error {
	if err := splitImageFlags(&repo, &tag); err != nil {
		return err
	}
	if strings.TrimSpace(tag) == "" {
		return fmt.Errorf("name the tag to deploy")
	}
	err := printDeployed(project, "deployed", output)(api.DeployEnvImage(project, service, env, kusoApi.DeployImageRequest{
		Tag: tag, Repository: repo, SkipImageCheck: skipCheck,
	}))
	return imageCheckHint(err)
}

var promoteCmd = &cobra.Command{
	Use:   "promote <project> <service>",
	Short: "Deploy exactly the image one environment runs to another",
	Long: `Move the image an environment runs to another environment: the same manifest,
no rebuild, the target's release hook first.

Refused unless the image has been seen running healthy where it comes from. For
a service kuso builds, also when the build was made for a pull request, when a
build-time value of the source environment is baked into the image, and (unless
you are a project admin) when the target deploys another branch. --force skips
the health and build-time checks and needs the project admin role; a pull
request's image is never promoted.

Undo it by deploying the earlier tag, or with 'kuso build rollback' for a service
kuso builds.`,
	Example: `  kuso promote shop web --from staging
  kuso promote shop web --from staging --to production --wait --yes`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(promoteYes, fmt.Sprintf(
			"Deploy the image %s/%s runs in %s to %s? Its pods restart on it.", args[0], args[1], promoteFrom, promoteTo)); err != nil {
			return err
		}
		return printDeployed(args[0], "promoted", promoteOutput)(api.PromoteImage(args[0], args[1], kusoApi.PromoteImageRequest{
			From: promoteFrom, To: promoteTo, Force: promoteForce,
		}))
	},
}

func printDeployed(project, verb, output string) func(*resty.Response, error) error {
	return func(resp *resty.Response, err error) error {
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var out kusoApi.DeployImageResult
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		rolloutWant = &out
		if output == "json" {
			return jsonOut(out)
		}
		fmt.Print(deployedLines(project, verb, out))
		return nil
	}
}

// rolloutWant is what this command deployed. A wait that ends on another
// image has not seen it serve: a newer deploy took its place.
var rolloutWant *kusoApi.DeployImageResult

// supersededBy is the image env runs instead of want, "" when it runs want or
// want still waits for its release hook.
func supersededBy(env map[string]any, want *kusoApi.DeployImageResult) string {
	spec := mapAt(env, "spec")
	img := mapAt(spec, "image")
	ref := asString(img["repository"]) + ":" + asString(img["tag"])
	digest := asString(img["digest"])
	if want == nil || asString(img["tag"]) == "" || len(mapAt(spec, "pendingImage")) > 0 {
		return ""
	}
	if ref == want.Image && (digest == "" || want.Digest == "" || digest == want.Digest) {
		return ""
	}
	return ref
}

func deployedLines(project, verb string, out kusoApi.DeployImageResult) string {
	what := fmt.Sprintf("%s/%s (%s)", project, displayService(out.Service), out.Environment)
	image := out.Image
	if out.Digest != "" {
		image += " (" + truncate(out.Digest, 19) + ")"
	}
	var s string
	switch {
	case out.Unchanged:
		s = fmt.Sprintf("%s already runs %s\n", what, image)
	case out.Pending:
		s = fmt.Sprintf("%s: %s deploys once its release hook succeeds\n", what, image)
	default:
		s = fmt.Sprintf("%s %s to %s\n", verb, image, what)
	}
	if out.ScanPending {
		s += "the vulnerability scan of this image has not finished, so it did not gate this deploy\n"
	}
	return s
}

// ownImageEnvs describes the environments a service-wide image change left
// alone. Best-effort: it only feeds a note.
func ownImageEnvs(project, service string) []string {
	resp, err := api.GetEnvironments(project)
	if checkRespErr(resp, err) != nil {
		return nil
	}
	var items []map[string]any
	if json.Unmarshal(resp.Body(), &items) != nil {
		return nil
	}
	return ownImageLines(items, project, service)
}

func ownImageLines(items []map[string]any, project, service string) []string {
	var out []string
	for _, e := range items {
		ann := mapAt(mapAt(e, "metadata"), "annotations")
		if asString(mapAt(e, "spec")["service"]) != project+"-"+service || asString(ann["kuso.sislelabs.com/own-image"]) == "" {
			continue
		}
		img := mapAt(mapAt(e, "spec"), "image")
		out = append(out, fmt.Sprintf("%s keeps its own image (%s)", envGroupOf(e), asString(img["tag"])))
	}
	sort.Strings(out)
	return out
}

// serviceSetEnvOnly are the `service set` flags --env allows; everything
// else belongs to the service and moves every environment.
var serviceSetEnvOnly = map[string]bool{
	"env": true, "image-tag": true, "image-repo": true, "skip-image-check": true,
	"wait": true, "wait-timeout": true, "timeout": true,
}

// setEnvImage is `service set --env <env> --image-tag <tag>`.
func setEnvImage(cmd *cobra.Command, project, service, env string) error {
	var other []string
	inherited := cmd.InheritedFlags()
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && !serviceSetEnvOnly[f.Name] && inherited.Lookup(f.Name) == nil {
			other = append(other, "--"+f.Name)
		}
	})
	if len(other) > 0 {
		sort.Strings(other)
		return fmt.Errorf("service set --env changes only one environment's image (--image-tag); %s applies to the whole service. Per-environment settings: kuso environment override %s %s --env %s --set <field>=<value>%s",
			strings.Join(other, ", "), project, service, env, overrideExample(cmd))
	}
	return deployEnvImage(project, service, env, serviceSetImageRepo, serviceSetImageTag, serviceSkipImageCheck, "")
}

// overrideExample spells the --set for a service set flag that has one.
func overrideExample(cmd *cobra.Command) string {
	for flag, field := range map[string]string{"replicas": "replicaCount", "port": "port"} {
		if f := cmd.Flags().Lookup(flag); f != nil && f.Changed {
			return fmt.Sprintf(" (here --set %s=%s)", field, f.Value.String())
		}
	}
	return ""
}

func init() {
	f := deployImageCmd.Flags()
	f.StringVar(&deployImageEnv, "env", "production", "environment to deploy to")
	f.StringVar(&deployImageTag, "tag", "", "tag to deploy, optionally <tag>@sha256:<digest>")
	f.StringVar(&deployImageRepo, "image-repo", "", "registry image (default: the one the environment runs; another needs the project admin role)")
	f.BoolVar(&deployImageFollow, "follow-service", false, "put the environment back on the service's image")
	f.BoolVar(&deployImageSkipCheck, "skip-image-check", false, "deploy a tag the registry says is missing")
	f.BoolVarP(&deployImageYes, "yes", "y", false, "skip the confirmation prompt of --follow-service")
	f.StringVarP(&deployImageOutput, "output", "o", "table", "output format [table, json]")
	addRolloutWait(deployImageCmd, "env")
	deployCmd.AddCommand(deployImageCmd)
	rootCmd.AddCommand(deployCmd)

	f = promoteCmd.Flags()
	f.StringVar(&promoteFrom, "from", "", "environment whose image to deploy (required)")
	f.StringVar(&promoteTo, "to", "production", "environment to deploy it to")
	f.BoolVar(&promoteForce, "force", false, "skip the health and build-time checks (project admin)")
	f.BoolVarP(&promoteYes, "yes", "y", false, "skip the confirmation prompt")
	f.StringVarP(&promoteOutput, "output", "o", "table", "output format [table, json]")
	_ = promoteCmd.MarkFlagRequired("from")
	addRolloutWait(promoteCmd, "to")
	rootCmd.AddCommand(promoteCmd)
}
