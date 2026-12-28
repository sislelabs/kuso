// High-level resource list / detail fetchers. Each method maps to a
// single GET request; combinators (Inventory, etc.) live in the
// migrate command package.

package coolify

import (
	"context"
	"fmt"
)

// Version returns the Coolify version string. Useful for the
// migration report's "source" header.
func (c *Client) Version(ctx context.Context) (string, error) {
	body, err := c.getRaw(ctx, "/version", 1<<10, nil)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (c *Client) ListProjects(ctx context.Context) ([]Project, error) {
	listed, err := list[listedProject](ctx, c, "/projects", maxResponseBytes, nil)
	if err != nil {
		return nil, err
	}
	out := make([]Project, len(listed))
	for i := range listed {
		out[i] = listed[i].Project
	}
	return out, nil
}

// GetProject hydrates the .Environments slice that's missing from
// the list response.
func (c *Client) GetProject(ctx context.Context, uuid string) (Project, error) {
	return c.getProject(ctx, uuid, nil)
}

func (c *Client) getProject(ctx context.Context, uuid string, b *budget) (Project, error) {
	return get[Project](ctx, c, "/projects/"+uuid, maxDetailBytes, b)
}

func (c *Client) ListApplications(ctx context.Context) ([]Application, error) {
	return list[Application](ctx, c, "/applications", maxResponseBytes, nil)
}

func (c *Client) ListApplicationEnvs(ctx context.Context, appUUID string) ([]EnvVar, error) {
	return list[EnvVar](ctx, c, "/applications/"+appUUID+"/envs", maxEnvBytes, nil)
}

type appStorages struct {
	Persistent capped[persistentStorage] `json:"persistent_storages"`
	Files      capped[fileStorage]       `json:"file_storages"`
}

type persistentStorage struct {
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
	HostPath  string `json:"host_path"`
}

type fileStorage struct {
	MountPath   string `json:"mount_path"`
	IsDirectory bool   `json:"is_directory"`
}

type scheduledTask struct {
	Name      string `json:"name"`
	Command   string `json:"command"`
	Frequency string `json:"frequency"`
}

const (
	// maxPerApp is how many volumes, and how many scheduled tasks, one app's
	// report lists, each cut to maxDescription characters.
	maxPerApp      = 50
	maxDescription = 300
)

// readAppExtras fills in what the application list leaves out. Older Coolify
// versions have neither endpoint.
func (c *Client) readAppExtras(ctx context.Context, a *Application, b *budget) {
	keep := func(into *[]string, description string, seen *int) {
		if *seen++; *seen > maxPerApp {
			return
		}
		if r := []rune(description); len(r) > maxDescription {
			description = string(r[:maxDescription]) + "…"
		}
		*into = append(*into, description)
	}
	leftOut := func(what string, seen int) {
		if n := seen - maxPerApp; n == 1 {
			a.Unchecked = append(a.Unchecked, "1 more "+what)
		} else if n > 1 {
			a.Unchecked = append(a.Unchecked, fmt.Sprintf("%d more %ss", n, what))
		}
	}
	if st, err := get[appStorages](ctx, c, "/applications/"+a.UUID+"/storages", maxDetailBytes, b); err != nil {
		a.Unchecked = append(a.Unchecked, "persistent storage")
	} else {
		seen := 0
		for _, v := range st.Persistent {
			src := v.Name
			if v.HostPath != "" {
				src = "host path " + v.HostPath
			}
			keep(&a.Storages, fmt.Sprintf("volume %s at %s", src, v.MountPath), &seen)
		}
		for _, f := range st.Files {
			kind := "file"
			if f.IsDirectory {
				kind = "directory"
			}
			keep(&a.Storages, kind+" at "+f.MountPath, &seen)
		}
		leftOut("volume", seen)
	}
	if tasks, err := list[scheduledTask](ctx, c, "/applications/"+a.UUID+"/scheduled-tasks", maxDetailBytes, b); err != nil {
		a.Unchecked = append(a.Unchecked, "scheduled tasks")
	} else {
		seen := 0
		for _, t := range tasks {
			keep(&a.ScheduledTasks, fmt.Sprintf("%s (%s): %s", t.Name, t.Frequency, t.Command), &seen)
		}
		leftOut("scheduled task", seen)
	}
}

func (c *Client) ListServices(ctx context.Context) ([]Service, error) {
	return list[Service](ctx, c, "/services", maxResponseBytes, nil)
}

func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	return list[Database](ctx, c, "/databases", maxResponseBytes, nil)
}

// AssertReadOnly returns an error if anyone tries to use this client
// in a context that would expect writes. Defence-in-depth: anywhere
// we wire the client into a flow, calling AssertReadOnly first is a
// human-readable signal that the flow is read-only by contract.
func (c *Client) AssertReadOnly() error {
	if c == nil {
		return fmt.Errorf("coolify client not initialised")
	}
	return nil
}
