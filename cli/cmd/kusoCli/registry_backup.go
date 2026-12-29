package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso registry backup`: a copy of the images environments run, in the
// backup bucket, so a lost registry volume doesn't mean rebuilding all of
// them.

type registryRun struct {
	State         string    `json:"state"`
	StartedAt     time.Time `json:"startedAt"`
	FinishedAt    time.Time `json:"finishedAt"`
	Snapshot      string    `json:"snapshot"`
	Error         string    `json:"error"`
	Warning       string    `json:"warning"`
	Images        int       `json:"images"`
	ImagesTotal   int       `json:"imagesTotal"`
	Uploaded      int       `json:"uploaded"`
	UploadedBytes int64     `json:"uploadedBytes"`
	Reused        int       `json:"reused"`
}

type registryBackupState struct {
	Enabled           bool         `json:"enabled"`
	Schedule          string       `json:"schedule"`
	RetentionDays     int          `json:"retentionDays"`
	LastSuccess       time.Time    `json:"lastSuccess"`
	NextRun           time.Time    `json:"nextRun"`
	StorageConfigured bool         `json:"storageConfigured"`
	Backup            *registryRun `json:"backup"`
	Restore           *registryRun `json:"restore"`
	Request           *struct {
		Kind string `json:"kind"`
	} `json:"request"`
	Health struct {
		Healthy bool   `json:"healthy"`
		Detail  string `json:"detail"`
	} `json:"health"`
}

func registryStamp(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func (r *registryRun) line(verb string) string {
	switch r.State {
	case "running":
		return fmt.Sprintf("running: %d of %d images, %d layers %s (%s)", r.Images, r.ImagesTotal, r.Uploaded, verb, humanBytes(r.UploadedBytes))
	case "failed":
		return "failed " + registryStamp(r.FinishedAt) + ": " + r.Error
	}
	return fmt.Sprintf("%s: %d images, %d layers %s (%s), %d already there", registryStamp(r.FinishedAt), r.Images, r.Uploaded, verb, humanBytes(r.UploadedBytes), r.Reused)
}

func renderRegistryBackup(w io.Writer, s registryBackupState) {
	if s.Enabled {
		keep := fmt.Sprintf("kept %d days", s.RetentionDays)
		if s.RetentionDays == 0 {
			keep = "kept forever"
		}
		fmt.Fprintf(w, "registry backup: on, %s (UTC), %s\n", s.Schedule, keep)
		fmt.Fprintf(w, "next run:        %s\n", registryStamp(s.NextRun))
	} else {
		fmt.Fprintln(w, "registry backup: off")
	}
	if !s.StorageConfigured {
		fmt.Fprintln(w, "storage:         not configured (kuso backup settings set)")
	}
	if s.Request != nil {
		fmt.Fprintf(w, "queued:          %s\n", s.Request.Kind)
	}
	if s.Backup != nil {
		fmt.Fprintf(w, "last backup:     %s\n", s.Backup.line("uploaded"))
		if s.Backup.Warning != "" {
			fmt.Fprintf(w, "  WARNING: %s\n", s.Backup.Warning)
		}
	}
	if s.Restore != nil {
		fmt.Fprintf(w, "last restore:    %s\n", s.Restore.line("pushed"))
	}
	if !s.Health.Healthy {
		fmt.Fprintf(w, "UNHEALTHY: %s\n", s.Health.Detail)
	}
}

func readRegistryBackup() (registryBackupState, []byte, error) {
	var s registryBackupState
	resp, err := api.RegistryBackup()
	if err := checkRespErr(resp, err); err != nil {
		return s, nil, fmt.Errorf("registry backup: %w", err)
	}
	if err := json.Unmarshal(resp.Body(), &s); err != nil {
		return s, nil, fmt.Errorf("decode response: %w", err)
	}
	return s, resp.Body(), nil
}

// waitRegistryRun polls until a run newer than before has ended.
func waitRegistryRun(w io.Writer, restore bool, before *registryRun, timeout time.Duration, every time.Duration) error {
	verb, what := "uploaded", "backup"
	if restore {
		verb, what = "pushed", "restore"
	}
	deadline := time.Now().Add(timeout)
	last := ""
	for {
		s, _, err := readRegistryBackup()
		if err != nil {
			return err
		}
		run := s.Backup
		if restore {
			run = s.Restore
		}
		ours := run != nil && (before == nil || run.StartedAt.After(before.StartedAt))
		if ours {
			if l := run.line(verb); l != last {
				fmt.Fprintln(w, l)
				last = l
			}
			switch run.State {
			case "succeeded":
				if run.Warning != "" {
					fmt.Fprintf(w, "WARNING: %s\n", run.Warning)
				}
				return nil
			case "failed":
				return fmt.Errorf("the %s failed: %s", what, run.Error)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the %s hasn't finished within %s; it goes on, see kuso registry backup status", what, timeout)
		}
		time.Sleep(every)
	}
}

var registryBackupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Back up the images environments run, and restore them (admin)",
	Long: `Copies the images that environments and crons run now from kuso's own
registry to the backup bucket (kuso backup settings set). Not the whole
registry: older builds stay where they are.

Layers are stored once and encrypted. A run uploads only what is new, and
old backups are deleted without touching a layer a kept one needs. The key
is part of kuso backup keys export; without it the backup can't be read.`,
}

func init() {
	needLogin := func() error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		return nil
	}
	var output string

	var schedule string
	var retention int
	enable := &cobra.Command{
		Use:   "enable",
		Short: "Back up on a schedule",
		Example: `  kuso registry backup enable
  kuso registry backup enable --schedule "0 4 * * *" --retention-days 30`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			on := true
			req := kusoApi.RegistryBackupSettings{Enabled: &on}
			if cmd.Flags().Changed("schedule") {
				req.Schedule = &schedule
			}
			if cmd.Flags().Changed("retention-days") {
				req.RetentionDays = &retention
			}
			resp, err := api.SetRegistryBackup(req)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("enable registry backup: %w", err)
			}
			var s registryBackupState
			if err := json.Unmarshal(resp.Body(), &s); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			renderRegistryBackup(cmd.OutOrStdout(), s)
			fmt.Fprintln(cmd.OutOrStdout(), "Export its key too, or a lost cluster takes the backup with it: kuso backup keys export --file <path>")
			return nil
		},
	}
	enable.Flags().StringVar(&schedule, "schedule", "", "five-field cron expression, UTC (default 30 2 * * *)")
	enable.Flags().IntVar(&retention, "retention-days", 14, "delete backups older than this, except the newest three; 0 keeps all")

	disable := &cobra.Command{
		Use:   "disable",
		Short: "Stop the schedule; what is stored stays",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			off := false
			resp, err := api.SetRegistryBackup(kusoApi.RegistryBackupSettings{Enabled: &off})
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("disable registry backup: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "registry backup is off; stored backups stay in the bucket")
			return nil
		},
	}

	status := &cobra.Command{
		Use:   "status",
		Short: "Show the schedule and how the last runs went",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			s, raw, err := readRegistryBackup()
			if err != nil {
				return err
			}
			if output == "json" {
				return jsonOut(json.RawMessage(raw))
			}
			renderRegistryBackup(cmd.OutOrStdout(), s)
			return nil
		},
	}
	status.Flags().StringVarP(&output, "output", "o", "table", "output format [table, json]")

	var wait bool
	var timeout time.Duration
	run := &cobra.Command{
		Use:   "run",
		Short: "Back up now; needs no schedule",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			before, _, err := readRegistryBackup()
			if err != nil {
				return err
			}
			resp, err := api.RunRegistryBackup()
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("start registry backup: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "registry backup started")
			if !wait {
				return nil
			}
			return waitRegistryRun(cmd.OutOrStdout(), false, before.Backup, timeout, 3*time.Second)
		},
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List stored backups, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			resp, err := api.ListRegistryBackups()
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("list registry backups: %w", err)
			}
			if output == "json" {
				return jsonOut(json.RawMessage(resp.Body()))
			}
			var out struct {
				Snapshots []struct {
					Name     string   `json:"name"`
					Images   int      `json:"images"`
					Bytes    int64    `json:"bytes"`
					Projects []string `json:"projects"`
					Error    string   `json:"error"`
				} `json:"snapshots"`
				OtherKeys []string `json:"otherKeys"`
			}
			if err := json.Unmarshal(resp.Body(), &out); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			w := cmd.OutOrStdout()
			if len(out.Snapshots) == 0 {
				emptyList(w, "no registry backups yet; start one with: kuso registry backup run")
			} else {
				tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "SNAPSHOT\tIMAGES\tSIZE\tPROJECTS")
				for _, s := range out.Snapshots {
					switch {
					case s.Error != "":
						fmt.Fprintf(tw, "%s\t-\t-\tUNREADABLE: %s\n", s.Name, s.Error)
					case s.Images == 0:
						fmt.Fprintf(tw, "%s\t-\t-\t-\n", s.Name)
					default:
						fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", s.Name, s.Images, humanBytes(s.Bytes), strings.Join(s.Projects, ", "))
					}
				}
				if err := tw.Flush(); err != nil {
					return err
				}
			}
			if len(out.OtherKeys) > 0 {
				fmt.Fprintf(w, "The bucket also holds backups sealed with another key (key id %s). Import that key (kuso backup keys import) to use them.\n", strings.Join(out.OtherKeys, ", "))
			}
			return nil
		},
	}
	list.Flags().StringVarP(&output, "output", "o", "table", "output format [table, json]")

	var project string
	var dryRun, yes bool
	restore := &cobra.Command{
		Use:   "restore [snapshot]",
		Short: "Put images the registry has lost back into it",
		Long: `Pushes the images of a stored backup (the newest unless you name one) that
the registry doesn't have. What is there already stays as it is. Pods that
couldn't pull their image start by themselves within a few minutes.`,
		Example: `  kuso registry backup restore --dry-run
  kuso registry backup restore --wait -y
  kuso registry backup restore 20261228T023000Z --project shop`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			req := kusoApi.RestoreRegistryRequest{Project: project, DryRun: true}
			if len(args) == 1 {
				req.Snapshot = args[0]
			}
			resp, err := api.RestoreRegistryBackup(req)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("plan registry restore: %w", err)
			}
			var plan struct {
				Snapshot string `json:"snapshot"`
				Push     []struct {
					Repo string `json:"repo"`
					Tag  string `json:"tag"`
				} `json:"push"`
				Present []string `json:"present"`
			}
			if err := json.Unmarshal(resp.Body(), &plan); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "backup %s: %d images to restore, %d already in the registry\n", plan.Snapshot, len(plan.Push), len(plan.Present))
			for _, i := range plan.Push {
				fmt.Fprintf(w, "  %s:%s\n", i.Repo, i.Tag)
			}
			if dryRun || len(plan.Push) == 0 {
				return nil
			}
			if err := confirmDestructive(yes, fmt.Sprintf("Push %d images into the registry?", len(plan.Push))); err != nil {
				return err
			}
			before, _, err := readRegistryBackup()
			if err != nil {
				return err
			}
			req.DryRun, req.Snapshot = false, plan.Snapshot
			resp, err = api.RestoreRegistryBackup(req)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("start registry restore: %w", err)
			}
			fmt.Fprintln(w, "registry restore started")
			if !wait {
				return nil
			}
			return waitRegistryRun(w, true, before.Restore, timeout, 3*time.Second)
		},
	}
	restore.Flags().StringVar(&project, "project", "", "only this project's images")
	restore.Flags().BoolVar(&dryRun, "dry-run", false, "show what is missing, push nothing")
	restore.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt")
	for _, c := range []*cobra.Command{run, restore} {
		c.Flags().BoolVar(&wait, "wait", false, "wait until it has finished")
		c.Flags().DurationVar(&timeout, "timeout", 2*time.Hour, "how long --wait waits")
	}

	registryBackupCmd.AddCommand(enable, disable, status, run, list, restore)
	registryCmd.AddCommand(registryBackupCmd)
}
