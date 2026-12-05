// service_volume_backup.go: `kuso service volume backup …` — scheduled and
// on-demand backups of a service's persistent disks, and restoring them.
package kusoCli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

type volumeBackupStatusView struct {
	Environment       string `json:"environment"`
	Production        bool   `json:"production"`
	StorageConfigured bool   `json:"storageConfigured"`
	Volumes           []struct {
		Volume        string `json:"volume"`
		MountPath     string `json:"mountPath"`
		Scheduled     bool   `json:"scheduled"`
		Schedule      string `json:"schedule"`
		RetentionDays int    `json:"retentionDays"`
		StopDuring    bool   `json:"stopDuring"`
		Unprotected   bool   `json:"unprotected"`
		Healthy       bool   `json:"healthy"`
		LastSuccessAt string `json:"lastSuccessAt"`
		Running       string `json:"running"`
		Detail        string `json:"detail"`
	} `json:"volumes"`
}

type volumeJobView struct {
	Job     string `json:"job"`
	Kind    string `json:"kind"`
	Phase   string `json:"phase"`
	Into    string `json:"into"`
	Message string `json:"message"`
}

// volumeHealthWord is the state a status row shows.
func volumeHealthWord(healthy, unprotected, scheduled bool) string {
	switch {
	case !scheduled:
		return "UNPROTECTED"
	case !healthy:
		return "FAILING"
	case unprotected:
		return "pending"
	}
	return "ok"
}

// volumePhase reports whether a Job phase is final, and the error it means.
func volumePhase(v volumeJobView) (done bool, err error) {
	switch v.Phase {
	case "Succeeded":
		return true, nil
	case "Failed":
		return true, fmt.Errorf("%s failed: %s", v.Job, v.Message)
	}
	return false, nil
}

func waitVolumeJob(project, service, volume, job, env string, timeout time.Duration) error {
	last := ""
	var final error
	err := newPoller(3*time.Second, timeout, 20).run("job "+job, func() (*resty.Response, error) {
		return api.VolumeBackupJob(project, service, volume, job, env)
	}, func(body []byte) (bool, error) {
		var v volumeJobView
		if err := json.Unmarshal(body, &v); err != nil {
			return false, fmt.Errorf("decode: %w", err)
		}
		if v.Phase != last {
			fmt.Fprintf(os.Stderr, "%s: %s\n", job, v.Phase)
			last = v.Phase
		}
		done, err := volumePhase(v)
		final = err
		return done, nil
	})
	if errors.Is(err, errPollTimeout) {
		return fmt.Errorf("%s is still %s after %s; it keeps running, check it with 'kuso service volume backup job'", job, last, timeout)
	}
	if err != nil {
		return err
	}
	return final
}

func needLogin() error {
	if api == nil {
		return fmt.Errorf("not logged in; run 'kuso login' first")
	}
	return nil
}

func newServiceVolumeBackupCmd() *cobra.Command {
	var output, env, schedule, into, confirm, file string
	var retention, size int
	var stop, yes, wait, skipSnapshot, force bool
	var timeout time.Duration

	group := &cobra.Command{
		Use:     "backup",
		Aliases: []string{"backups"},
		Short:   "Back up a service's volumes and restore them",
		Long: `Encrypted copies of a service volume in the instance's backup bucket
(kuso backup settings set). Schedules run for production only; every
environment can be backed up and restored on demand.

A backup of a running service is taken while it runs. kuso notices when
files change during the copy, tries again, and marks the result "changed"
if it never found a quiet moment; an embedded database (SQLite) in such a
copy can be damaged. --stop stops the service for the copy instead.`,
	}
	addEnv := func(c *cobra.Command) {
		c.Flags().StringVar(&env, "env", "", "environment (default production)")
	}
	addWait := func(c *cobra.Command) {
		c.Flags().BoolVar(&wait, "wait", false, "wait for the job to finish")
		c.Flags().DurationVar(&timeout, "timeout", 2*time.Hour, "how long --wait waits")
	}

	status := &cobra.Command{
		Use:     "status <project> <service>",
		Short:   "Show which volumes are backed up, and whether it works",
		Example: `  kuso service volume backup status shop api`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			resp, err := api.VolumeBackupStatus(args[0], args[1], env)
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			var v volumeBackupStatusView
			if err := json.Unmarshal(resp.Body(), &v); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			if output == "json" {
				var raw any
				_ = json.Unmarshal(resp.Body(), &raw)
				return jsonOut(raw)
			}
			if !v.StorageConfigured {
				fmt.Fprintln(os.Stderr, "backup storage is not configured on this instance (kuso backup settings set)")
			}
			if len(v.Volumes) == 0 {
				fmt.Printf("%s has no volumes\n", v.Environment)
				return nil
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"VOLUME", "SCHEDULE", "KEEP", "STOPS", "LAST SUCCESS", "STATE", "DETAIL"})
			for _, r := range v.Volumes {
				keep := "-"
				if r.Scheduled {
					keep = fmt.Sprintf("%dd", r.RetentionDays)
					if r.RetentionDays == 0 {
						keep = "forever"
					}
				}
				detail := r.Detail
				if r.Running != "" {
					detail = "running: " + r.Running
				}
				t.Append([]string{r.Volume, orDash(r.Schedule), keep, boolText(r.StopDuring), orDash(r.LastSuccessAt), volumeHealthWord(r.Healthy, r.Unprotected, r.Scheduled), detail})
			}
			t.Render()
			return nil
		},
	}
	addEnv(status)
	status.Flags().StringVarP(&output, "output", "o", "table", "output format [table, json]")

	list := &cobra.Command{
		Use:     "list <project> <service> <volume>",
		Aliases: []string{"ls"},
		Short:   "List a volume's stored backups, newest first",
		Example: `  kuso service volume backup list shop api uploads`,
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			resp, err := api.ListVolumeBackups(args[0], args[1], args[2], env)
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			var items []struct {
				Key         string `json:"key"`
				Size        int64  `json:"size"`
				When        string `json:"when"`
				Kind        string `json:"kind"`
				Consistency string `json:"consistency"`
				Stopped     bool   `json:"stopped"`
			}
			if err := json.Unmarshal(resp.Body(), &items); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			if output == "json" {
				return jsonOut(items)
			}
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"KEY", "SIZE", "WHEN", "KIND", "COPY"})
			for _, b := range items {
				state := orDash(b.Consistency)
				if b.Stopped {
					state = "stopped"
				}
				t.Append([]string{b.Key, fmt.Sprintf("%d", b.Size), b.When, b.Kind, state})
			}
			t.Render()
			return nil
		},
	}
	addEnv(list)
	list.Flags().StringVarP(&output, "output", "o", "table", "output format [table, json]")

	setBackup := func(args []string, change func(*kusoApi.VolumeBackupSettings)) (kusoApi.VolumeBackupSettings, error) {
		var next kusoApi.VolumeBackupSettings
		cur, err := fetchServiceSpec(args[0], args[1])
		if err != nil {
			return next, err
		}
		vols := append([]kusoApi.VolumePatch{}, cur.Spec.Volumes...)
		found := false
		for i := range vols {
			if vols[i].Name != args[2] {
				continue
			}
			found = true
			if vols[i].Backup != nil {
				next = *vols[i].Backup
			}
			change(&next)
			vols[i].Backup = &next
		}
		if !found {
			return next, fmt.Errorf("volume %q not found", args[2])
		}
		resp, err := api.PatchService(args[0], args[1], kusoApi.PatchServiceRequest{Volumes: &vols})
		return next, checkRespErr(resp, err)
	}

	enable := &cobra.Command{
		Use:     "enable <project> <service> <volume>",
		Aliases: []string{"schedule"},
		Short:   "Back up a volume on a schedule",
		Long: `Turn on scheduled backups of a volume in production. Settings you don't
pass keep their value (first time: every night at 02:30 UTC, kept 14 days).
The service isn't restarted.

--stop stops the service while its volume is copied, which is what an
embedded database needs for a clean copy. It is down for as long as the
copy takes, at most an hour.`,
		Example: `  kuso service volume backup enable shop api uploads
  kuso service volume backup enable shop vault data --schedule "0 4 * * *" --retention 30 --stop`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			_, err := setBackup(args, func(b *kusoApi.VolumeBackupSettings) {
				b.Enabled = true
				if cmd.Flags().Changed("schedule") {
					b.Schedule = schedule
				}
				if cmd.Flags().Changed("retention") {
					r := retention
					b.RetentionDays = &r
				}
				if cmd.Flags().Changed("stop") {
					b.StopDuring = stop
				}
			})
			if err != nil {
				return fmt.Errorf("enable backups: %w", err)
			}
			fmt.Printf("scheduled backups of volume %s on %s/%s are on\n", args[2], args[0], args[1])
			return nil
		},
	}
	enable.Flags().StringVar(&schedule, "schedule", "", "5-field cron expression (UTC)")
	enable.Flags().IntVar(&retention, "retention", 14, "delete backups older than N days; 0 = keep forever")
	enable.Flags().BoolVar(&stop, "stop", false, "stop the service while its volume is copied")

	disable := &cobra.Command{
		Use:     "disable <project> <service> <volume>",
		Aliases: []string{"unschedule"},
		Short:   "Stop scheduled backups of a volume (stored ones are kept)",
		Example: `  kuso service volume backup disable shop api uploads --yes`,
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			if err := confirmDestructive(yes, fmt.Sprintf(
				"Stop scheduled backups of volume %s on %s/%s? No new ones are taken until you turn them on again.", args[2], args[0], args[1])); err != nil {
				return err
			}
			if _, err := setBackup(args, func(b *kusoApi.VolumeBackupSettings) { b.Enabled = false }); err != nil {
				return fmt.Errorf("disable backups: %w", err)
			}
			fmt.Printf("scheduled backups of volume %s on %s/%s are off\n", args[2], args[0], args[1])
			return nil
		},
	}
	disable.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt")

	run := &cobra.Command{
		Use:   "run <project> <service> <volume>",
		Short: "Back up a volume now",
		Long: `Back up a volume now. It needs no schedule, works in any environment, and
for a sleeping or stopped service. --stop stops the service for the copy
(--stop=false copies a volume that normally stops while it runs).`,
		Example: `  kuso service volume backup run shop api uploads --wait
  kuso service volume backup run shop vault data --env staging --stop`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			req := kusoApi.RunVolumeBackupRequest{Env: env}
			if cmd.Flags().Changed("stop") {
				s := stop
				req.Stop = &s
			}
			resp, err := api.RunVolumeBackup(args[0], args[1], args[2], req)
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("run backup: %w", err)
			}
			var out struct {
				Job   string `json:"job"`
				Stops bool   `json:"stops"`
			}
			_ = json.Unmarshal(resp.Body(), &out)
			fmt.Printf("backup of volume %s started (job %s)\n", args[2], out.Job)
			if out.Stops {
				fmt.Println("the service is stopped while the volume is copied")
			}
			if wait {
				return waitVolumeJob(args[0], args[1], args[2], out.Job, env, timeout)
			}
			return nil
		},
	}
	addEnv(run)
	addWait(run)
	run.Flags().BoolVar(&stop, "stop", false, "stop the service while its volume is copied (default: the volume's setting)")

	restore := &cobra.Command{
		Use:   "restore <project> <service> <volume> <key>",
		Short: "Restore a volume backup into a new volume, or in place (DESTRUCTIVE)",
		Long: `--into <name> restores into a new volume and touches nothing that is in
use. Mount it with 'kuso service volume add <project> <service> <name>
--mount <path>' when the restore is done.

Without --into the backup replaces every file in the volume. --confirm must
echo the volume's name. The service is stopped, its current files are backed
up first (--skip-snapshot opts out), and it starts again afterwards. If
anything fails before the swap the volume is left as it was.

The archive's checksum and signature are verified before anything is
unpacked.`,
		Example: `  kuso service volume backup restore shop api uploads shop/.volumes/shop-api-production/uploads/20261130T023000Z.tar.gz --into uploads-old --wait
  kuso service volume backup restore shop api uploads <key> --confirm uploads --wait`,
		Args: cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			if into == "" && confirm != args[2] {
				return fmt.Errorf("this replaces every file in volume %q: re-run with --confirm %s, or restore beside it with --into <new-volume>", args[2], args[2])
			}
			resp, err := api.RestoreVolumeBackup(args[0], args[1], args[2], kusoApi.RestoreVolumeRequest{
				Env: env, Key: args[3], Into: into, Confirm: confirm, SkipSnapshot: skipSnapshot, SizeGi: size,
			})
			if err := checkRespErr(resp, err); err != nil {
				return fmt.Errorf("restore: %w", err)
			}
			var out struct {
				Job string `json:"job"`
			}
			_ = json.Unmarshal(resp.Body(), &out)
			if into == "" {
				fmt.Printf("restore of volume %s started (job %s); the service is stopped until it is done\n", args[2], out.Job)
			} else {
				fmt.Printf("restore into new volume %s started (job %s)\n", into, out.Job)
			}
			if !wait {
				return nil
			}
			if err := waitVolumeJob(args[0], args[1], args[2], out.Job, env, timeout); err != nil {
				return err
			}
			if into != "" {
				fmt.Printf("mount it: kuso service volume add %s %s %s --mount <path>\n", args[0], args[1], into)
			}
			return nil
		},
	}
	addEnv(restore)
	addWait(restore)
	restore.Flags().StringVar(&into, "into", "", "restore into a new volume with this name")
	restore.Flags().StringVar(&confirm, "confirm", "", "echo the volume's name to replace its files in place")
	restore.Flags().BoolVar(&skipSnapshot, "skip-snapshot", false, "don't back up the current files before replacing them")
	restore.Flags().IntVar(&size, "size", 0, "size of the new volume in Gi (default: the original's)")

	job := &cobra.Command{
		Use:     "job <project> <service> <volume> <job>",
		Short:   "Show the state of a backup or restore job",
		Example: `  kuso service volume backup job shop api uploads shop-api-production-0123456789-vr-1796000000`,
		Args:    cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			resp, err := api.VolumeBackupJob(args[0], args[1], args[2], args[3], env)
			if err := checkRespErr(resp, err); err != nil {
				return err
			}
			var v volumeJobView
			if err := json.Unmarshal(resp.Body(), &v); err != nil {
				return fmt.Errorf("decode: %w", err)
			}
			if output == "json" {
				return jsonOut(v)
			}
			fmt.Printf("%s (%s): %s\n", v.Job, v.Kind, v.Phase)
			if v.Message != "" {
				fmt.Println(v.Message)
			}
			return nil
		},
	}
	addEnv(job)
	job.Flags().StringVarP(&output, "output", "o", "table", "output format [table, json]")

	download := &cobra.Command{
		Use:   "download <project> <service> <volume> <key>",
		Short: "Download a stored volume backup, decrypted (.tar.gz)",
		Long: `Download a stored volume backup as a plain .tar.gz. It is the app's whole
dataset, so it needs the admin role; treat the file like a credential.`,
		Example: `  kuso service volume backup download shop api uploads <key> --file uploads.tar.gz`,
		Args:    cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needLogin(); err != nil {
				return err
			}
			resp, err := api.DownloadVolumeBackup(args[0], args[1], args[2], args[3], env)
			if err := downloadRespErr(resp, err); err != nil {
				return fmt.Errorf("download: %w", err)
			}
			defer resp.RawBody().Close()
			out := file
			if out == "" {
				out = filepath.Base(filenameFromResp(resp.Header().Get("Content-Disposition")))
				if out == "" || out == "." || out == string(filepath.Separator) {
					out = args[2] + ".tar.gz"
				}
			}
			n, err := writeVerifiedBackup(out, resp.RawBody(), responseTrailer(resp), force)
			if err != nil {
				return err
			}
			fmt.Printf("wrote %d bytes to %s\n", n, out)
			return nil
		},
	}
	addEnv(download)
	download.Flags().StringVar(&file, "file", "", "output file (default: name from server)")
	download.Flags().BoolVar(&force, "force", false, "overwrite the output file if it already exists")

	group.AddCommand(status, list, enable, disable, run, restore, job, download)
	return group
}
