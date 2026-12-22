package kusoCli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/spf13/cobra"
)

func init() {
	one := envListCmd.RunE
	envListCmd.Use = "list <project> [service]"
	envListCmd.Args = cobra.RangeArgs(1, 2)
	envListCmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 2 || api == nil {
			return one(cmd, args)
		}
		return envListProject(cmd, args[0], one)
	}
}

// envListProject runs the one-service listing for every service of the
// project, grouped under the service's name. JSON is one object keyed by
// service.
func envListProject(cmd *cobra.Command, project string, one func(*cobra.Command, []string) error) error {
	services, err := projectServiceNames(project)
	if err != nil {
		return err
	}
	if len(services) == 0 && outputFormat != "json" {
		fmt.Printf("project %s has no services\n", project)
		return nil
	}
	if outputFormat != "json" {
		for i, s := range services {
			if i > 0 {
				fmt.Println()
			}
			fmt.Printf("== %s ==\n", s)
			if err := one(cmd, []string{project, s}); err != nil {
				return fmt.Errorf("%s: %w", s, err)
			}
		}
		return nil
	}
	all := map[string]json.RawMessage{}
	for _, s := range services {
		out, err := stdoutOf(func() error { return one(cmd, []string{project, s}) })
		if err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
		all[s] = json.RawMessage(bytes.TrimSpace(out))
	}
	return jsonOut(all)
}

// projectServiceNames is the project's services by short name, without
// the per-environment copies.
func projectServiceNames(project string) ([]string, error) {
	resp, err := api.GetServices(project)
	if err := checkRespErr(resp, err); err != nil {
		return nil, fmt.Errorf("fetch services: %w", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(resp.Body(), &items); err != nil {
		return nil, fmt.Errorf("decode services: %w", err)
	}
	var names []string
	for _, s := range items {
		if _, isCopy := copyOf(s, project); isCopy {
			continue
		}
		names = append(names, stripPrefix(resourceName(s), project+"-"))
	}
	sort.Strings(names)
	return names, nil
}

// stdoutOf runs fn with os.Stdout captured: the listing writes there
// directly and the JSON form needs each service's document to merge.
func stdoutOf(fn func() error) ([]byte, error) {
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	os.Stdout = w
	done := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	return <-done, runErr
}
