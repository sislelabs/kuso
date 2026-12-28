// Environment lookups the tools share, and the whole-project half of
// `manage_environment`: every service of a project copied or removed at once.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type serviceEnv struct {
	Metadata struct {
		Name        string            `json:"name"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Service         string   `json:"service"`
		Kind            string   `json:"kind"`
		AdditionalHosts []string `json:"additionalHosts"`
		WildcardDomains []struct {
			Host string `json:"host"`
		} `json:"wildcardDomains"`
	} `json:"spec"`
}

func (e serviceEnv) name() string {
	return fallback(e.Metadata.Labels["kuso.sislelabs.com/env"], envShortName(e.Metadata.Name, e.Spec.Service, e.Spec.Kind))
}

// findServiceEnv is service's environment called env, also when it is the
// copy an env group made (web in staging runs as web-staging).
func findServiceEnv(ctx context.Context, client *kusoclient.Client, project, service, env string) (serviceEnv, error) {
	var envs []serviceEnv
	if err := client.GetJSON(ctx, apiPath("api", "projects", project, "envs"), &envs); err != nil {
		return serviceEnv{}, fmt.Errorf("list environments: %w", err)
	}
	mine := shortServiceName(service, project)
	var have []string
	for _, e := range envs {
		svc := shortServiceName(e.Spec.Service, project)
		src := shortServiceName(e.Metadata.Annotations["kuso.sislelabs.com/env-group-source-service"], project)
		if svc != mine && src != mine && (src != "" || svc != mine+"-"+e.name()) {
			continue
		}
		if e.name() == env {
			return e, nil
		}
		have = append(have, e.name())
	}
	if len(have) == 0 {
		return serviceEnv{}, fmt.Errorf("%s has no service %s with an environment %s", project, mine, env)
	}
	slices.Sort(have)
	return serviceEnv{}, fmt.Errorf("%s/%s has no environment %s; it has %s", project, mine, env, strings.Join(slices.Compact(have), ", "))
}

// requireEnvDomain fails when the environment doesn't serve host, which the
// server's remove answers with success.
func requireEnvDomain(ctx context.Context, client *kusoclient.Client, project, service, env, host string) error {
	e, err := findServiceEnv(ctx, client, project, service, env)
	if err != nil {
		return err
	}
	hosts := slices.Clone(e.Spec.AdditionalHosts)
	for _, w := range e.Spec.WildcardDomains {
		hosts = append(hosts, w.Host)
	}
	if !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, strings.TrimSpace(host)) }) {
		return fmt.Errorf("%s is not a domain of %s/%s in %s, nothing was removed; domain_status lists them", host, project, service, env)
	}
	return nil
}

type envGroup struct {
	Services  []string `json:"services"`
	Addons    []string `json:"addons"`
	Warnings  []string `json:"warnings"`
	Operation *struct {
		State string `json:"state"`
		Error string `json:"error"`
	} `json:"operation"`
}

func createProjectEnv(ctx context.Context, client *kusoclient.Client, args manageEnvironmentArgs) (string, error) {
	if args.Branch != "" || args.Host != "" || args.SeedFrom != "" {
		return "", errors.New("branch, host and seedFrom need service; without it every service is copied and follows production's branch until set_branch")
	}
	body := map[string]any{"name": args.Name}
	if args.ShareAddons {
		var addons []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := client.GetJSON(ctx, apiPath("api", "projects", args.Project, "addons"), &addons); err != nil {
			return "", fmt.Errorf("list addons: %w", err)
		}
		policy := map[string]string{}
		for _, a := range addons {
			policy[strings.TrimPrefix(a.Metadata.Name, args.Project+"-")] = "shared"
		}
		body["addonPolicy"] = policy
	}
	var out envGroup
	if err := client.PostJSON(ctx, apiPath("api", "projects", args.Project, "env-groups"), body, &out); err != nil {
		return "", err
	}
	if op := out.Operation; op != nil && op.State == "failed" {
		return "", errors.New(op.Error)
	}
	text := fmt.Sprintf("environment %s of %s created: %s", args.Name, args.Project, strings.Join(out.Services, ", "))
	if op := out.Operation; op != nil && op.State == "running" {
		text = fmt.Sprintf("environment %s of %s is still being created on the server; status shows its services as they come up", args.Name, args.Project)
	}
	text += "\nit runs production's images and follows production's branch; give a service its own with set_branch, then build env=" + args.Name
	for _, w := range out.Warnings {
		text += "\nwarning: " + clip(w, 300)
	}
	return text, nil
}

func deleteProjectEnv(ctx context.Context, client *kusoclient.Client, args manageEnvironmentArgs) (string, error) {
	base := apiPath("api", "projects", args.Project, "env-groups", args.Name)
	if !args.WholeProj {
		var g envGroup
		if err := client.GetJSON(ctx, base, &g); err != nil {
			return "", err
		}
		return "", fmt.Errorf("nothing was deleted: without service this deletes %s from the whole project: %s; and its databases with their data: %s. Tell the user, and only on their go retry with wholeProject=true; for one service's environment pass service",
			args.Name, fallback(strings.Join(g.Services, ", "), "no services"), fallback(strings.Join(g.Addons, ", "), "none"))
	}
	path := base + "?confirm=" + url.QueryEscape(args.ConfirmName)
	status, msg, err := deleteKept(ctx, client, path)
	switch {
	case err != nil:
		return "", err
	case status == http.StatusAccepted:
		return fmt.Sprintf("environment %s of %s is still being deleted on the server", args.Name, args.Project), nil
	}
	return fallback(msg, fmt.Sprintf("environment %s of %s deleted from every service", args.Name, args.Project)), nil
}

// deleteKept sends a delete and returns what the server says became of the
// object: with the recycle bin on, until when it can be restored.
func deleteKept(ctx context.Context, client *kusoclient.Client, path string) (int, string, error) {
	status, body, err := client.Raw(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return 0, "", err
	}
	if status >= 300 {
		return status, "", client.APIError(status, path, body)
	}
	var out struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &out)
	return status, out.Message, nil
}
