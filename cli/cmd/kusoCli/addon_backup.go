package kusoCli

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
	"github.com/olekukonko/tablewriter"
	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso addon-backup` — list S3 backups + restore (in-place or
// into a sibling). Distinct from `kuso backup` which dumps the
// kuso server's own SQLite.

var addonBackupCmd = &cobra.Command{
	Use:     "addon-backup",
	Aliases: []string{"addon-backups", "abackup"},
	Short:   "List addon S3 backups + restore",
}

var addonBackupListCmd = &cobra.Command{
	Use:     "list <project> <addon>",
	Aliases: []string{"ls"},
	Short:   "List S3 backup objects for an addon",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.ListAddonBackups(args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var items []map[string]any
		if err := json.Unmarshal(resp.Body(), &items); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch outputFormat {
		case "json":
			return jsonOut(items)
		default:
			t := tablewriter.NewWriter(os.Stdout)
			t.SetHeader([]string{"KEY", "SIZE", "WHEN", "KIND"})
			for _, b := range items {
				t.Append([]string{
					asString(b["key"]),
					backupSize(b["size"]),
					asString(b["when"]),
					backupKind(b),
				})
			}
			t.Render()
			return nil
		}
	},
}

// backupKind is "" for a scheduled or manual dump, and for the copy a
// restore took first: which backup that restore loaded and who ran it.
func backupKind(b map[string]any) string {
	if asString(b["kind"]) != "pre-restore" {
		return asString(b["kind"])
	}
	s := "before restore"
	if k := asString(b["restoredKey"]); k != "" {
		s += " of " + path.Base(strings.TrimSuffix(k, "/"))
	}
	if by := asString(b["restoredBy"]); by != "" {
		s += " by " + by
	}
	return s
}

func backupSize(v any) string {
	if n, ok := v.(float64); ok {
		return humanBytes(int64(n))
	}
	return asString(v)
}

var addonBackupRestoreInto string
var addonBackupRestoreConfirm string
var addonBackupRestoreAllowUnverified bool
var addonBackupRestoreSkipSnapshot bool
var addonBackupRestoreReplace bool

// resolveRestoreConfirm computes the `confirm` value to send and
// rejects an unconfirmed restore. The dumps are --clean, so the
// destination (the addon itself, or the --into sibling) is overwritten
// either way and --confirm must echo the destination's name.
func resolveRestoreConfirm(addon, into, confirmFlag string) (string, error) {
	dest := addon
	if into != "" {
		dest = into
	}
	if confirmFlag != dest {
		return "", fmt.Errorf("restore overwrites %q's live data — re-run with --confirm %s", dest, dest)
	}
	return dest, nil
}

var addonBackupRestoreCmd = &cobra.Command{
	Use:   "restore <project> <addon> <key>",
	Short: "Restore an S3 backup. Default = in-place (DESTRUCTIVE)",
	Long: `Restores the chosen backup into either the source addon (overwriting
existing data) or a sibling addon (--into <name>), whose existing tables
are overwritten while the source stays untouched. --confirm must echo the
destination name. The server creates a one-shot Job that runs gunzip | psql.

The target addon must already exist + be the same engine as the source.

Before overwriting, the destination's scheduled backup runs once and the
restore waits for that snapshot to upload (--skip-snapshot opts out). Only
one restore may run against a destination at a time.

A postgres backup only drops what it contains. When a migration has added
objects since, the restore rolls back; --replace empties the database first,
in the same transaction, so the result is exactly the backup.

An s3 restore overwrites the objects the snapshot holds and keeps any
written since; restore into an empty addon with --into for exactly the
snapshot.

A mysql or mongodb restore is the same: tables and collections in the
backup are replaced, ones created after it are kept. Restore into a fresh
addon with --into for exactly the backup.`,
	Example: `  kuso addon-backup restore myproj postgres myproj/postgres/20260504T030000Z.sql.gz --confirm postgres
  kuso addon-backup restore myproj postgres myproj/postgres/20260504T030000Z.sql.gz --confirm postgres --wait
  kuso addon-backup restore myproj postgres myproj/postgres/20260504T030000Z.sql.gz --into postgres-rehearse --confirm postgres-rehearse`,
	Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Every restore overwrites its destination; the server demands the
		// destination addon name echoed in `confirm`. Fail early with a
		// clear message rather than letting the server 400.
		confirm, err := resolveRestoreConfirm(args[1], addonBackupRestoreInto, addonBackupRestoreConfirm)
		if err != nil {
			return err
		}
		req := kusoApi.RestoreBackupRequest{Key: args[2], Into: addonBackupRestoreInto, Confirm: confirm, AllowUnverified: addonBackupRestoreAllowUnverified, SkipSnapshot: addonBackupRestoreSkipSnapshot, Replace: addonBackupRestoreReplace}
		resp, err := api.RestoreAddonBackup(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		var body struct {
			Job         string `json:"job"`
			SnapshotJob string `json:"snapshotJob"`
			Warning     string `json:"warning"`
		}
		_ = json.Unmarshal(resp.Body(), &body)
		if addonBackupRestoreOutput == "json" {
			return restoreJSON(args[0], resp.Body(), confirm, body.Job)
		}
		dest := args[1] + " (in-place / destructive)"
		if addonBackupRestoreInto != "" {
			dest = addonBackupRestoreInto + " (non-destructive)"
		}
		if body.SnapshotJob != "" {
			fmt.Printf("pre-restore snapshot job %s started; the restore waits for it to upload\n", body.SnapshotJob)
		}
		if body.Warning != "" {
			fmt.Fprintf(os.Stderr, "warning: %s\n", body.Warning)
		}
		fmt.Printf("restore job %s started → %s\n", body.Job, dest)
		if !addonBackupRestoreWait {
			fmt.Printf("  follow it: kuso addon-backup status %s %s %s\n", args[0], confirm, body.Job)
			return nil
		}
		run, err := waitAddonJob(args[0], confirm, body.Job, addonBackupRestoreTimeout)
		if err != nil {
			return err
		}
		if err := run.failure("restore job"); err != nil {
			return err
		}
		fmt.Printf("restored %s into %s\n", args[2], confirm)
		return nil
	},
}

var (
	addonBackupDownloadOutput string
	// addonBackupDownloadLegacyOutput backs the retired -o/--output —
	// see rejectRetiredOutputFlag in backup.go for why it errors.
	addonBackupDownloadLegacyOutput string
	addonBackupDownloadForce        bool
	addonBackupDownloadKey          string
)

var addonBackupDownloadCmd = &cobra.Command{
	Use:   "download <project> <addon>",
	Short: "Download an on-demand dump of the addon to a local file",
	Long: `Streams a fresh dump of the addon to disk — no S3 config
required. Works even when scheduled backups aren't set up. The dump is
written to a temp file next to the destination, verified, then moved
into place; it is not subject to the CLI's KUSO_CLI_TIMEOUT.

  postgres → gzipped pg_dump SQL (.sql.gz)
  s3       → gzipped tar of every object in the bucket (.tar.gz)

For the other kinds, schedule a backup and use --key.

The dump is the addon's entire dataset — treat the output like a
credential. Admin role required.

--key downloads a stored scheduled backup (a key from 'addon-backup list')
instead of taking a fresh dump.`,
	Example: `  kuso addon-backup download myproj db
  kuso addon-backup download myproj db --file /tmp/db.sql.gz
  kuso addon-backup download myproj db --key myproj/myproj-db/2026-11-09T03-00-00Z.sql.gz`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		// Retired-flag check before the login gate — see backup.go.
		if cmd.Flags().Changed("output") {
			return rejectRetiredOutputFlag("kuso addon-backup download", addonBackupDownloadLegacyOutput)
		}
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		var resp *resty.Response
		var err error
		if addonBackupDownloadKey != "" {
			resp, err = api.DownloadAddonBackupObject(args[0], args[1], addonBackupDownloadKey)
		} else {
			resp, err = api.DownloadAddonBackup(args[0], args[1])
		}
		if err := downloadRespErr(resp, err); err != nil {
			return fmt.Errorf("download: %w", err)
		}
		defer resp.RawBody().Close()
		// --file is user-chosen and used verbatim (incl. any path they
		// typed). The server-derived Content-Disposition name is NOT
		// trusted: a hostile/spoofing server could send
		// filename="../../.ssh/authorized_keys". Constrain it to a bare
		// basename in the cwd so it can never escape the working dir.
		out := addonBackupDownloadOutput
		if out == "" {
			name := filepath.Base(filenameFromResp(resp.Header().Get("Content-Disposition")))
			if name == "" || name == "." || name == string(filepath.Separator) {
				// Fall back to a sensible default; the server always
				// sends Content-Disposition, so this only trips on an
				// odd proxy or a hostile filename we just rejected.
				name = fmt.Sprintf("%s-%s.gz", args[0], args[1])
			}
			out = name
		}
		n, err := writeVerifiedBackup(out, resp.RawBody(), responseTrailer(resp), addonBackupDownloadForce)
		if err != nil {
			return err
		}
		fmt.Printf("wrote %d bytes to %s\n", n, out)
		return nil
	},
}

// backupStatusTrailer mirrors the server's completion trailer (see
// streamGzipCommand in server-go backup_download.go).
const backupStatusTrailer = "X-Kuso-Backup-Status"

// verifyBackupStream rejects a download that isn't a complete dump. The
// server can only discover a failed pg_dump after it has sent 200, so the
// status code proves nothing: trust the completion trailer when present
// and always decompress the whole body, since a proxy may strip trailers
// and the server leaves a failed stream's gzip unterminated. An empty
// payload is a failure too — pg_dump never emits zero bytes, and that is
// exactly what pre-fix servers shipped when the dump died.
func verifyBackupStream(body io.Reader, trailer http.Header) error {
	if st := trailer.Get(backupStatusTrailer); st != "" && st != "ok" {
		return fmt.Errorf("server reported the dump failed (%s: %s) — check the server log", backupStatusTrailer, st)
	}
	zr, err := gzip.NewReader(body)
	if err != nil {
		return fmt.Errorf("download is not a gzip archive: %w", err)
	}
	n, err := io.Copy(io.Discard, zr)
	if err != nil {
		return fmt.Errorf("download is incomplete (the dump likely failed mid-stream): %w", err)
	}
	if n == 0 {
		return fmt.Errorf("download is empty — the dump failed on the server")
	}
	return nil
}

// downloadRespErr is checkRespErr for a Download response, whose body
// was left unread: on a non-2xx it reads (a bounded slice of) the error
// body itself and closes it.
func downloadRespErr(resp *resty.Response, err error) error {
	if err != nil {
		return err
	}
	if resp == nil || resp.RawResponse == nil {
		return fmt.Errorf("nil response")
	}
	if resp.StatusCode() >= 300 {
		defer resp.RawBody().Close()
		body, _ := io.ReadAll(io.LimitReader(resp.RawBody(), 64<<10))
		return newAPIError(resp.StatusCode(), string(body))
	}
	return nil
}

// responseTrailer returns a getter for the response trailer, which is
// only populated once the body has been read to EOF.
func responseTrailer(resp *resty.Response) func() http.Header {
	return func() http.Header {
		if resp.RawResponse == nil {
			return nil
		}
		return resp.RawResponse.Trailer
	}
}

// writeVerifiedBackup streams body to a temp file next to out, verifies
// it, and only then moves it into place, so a failed dump never leaves a
// success-looking file behind and a large dump is never held in memory.
// Without force, an existing file is never overwritten — a backup dump
// is exactly the kind of thing you don't want to clobber by accident.
// trailer may be nil; it is called after the body has been fully read.
func writeVerifiedBackup(out string, body io.Reader, trailer func() http.Header, force bool) (int64, error) {
	existsErr := fmt.Errorf("%s already exists; re-run with --force to overwrite", out)
	if !force {
		// Checked up front too so a multi-GB download isn't wasted.
		if _, err := os.Lstat(out); err == nil {
			return 0, existsErr
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".kuso-download-*")
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", out, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed
	n, err := io.Copy(tmp, body)
	if err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("download: %w", err)
	}
	var tr http.Header
	if trailer != nil {
		tr = trailer()
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("write %s: %w", out, err)
	}
	if err := verifyBackupStream(tmp, tr); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, fmt.Errorf("write %s: %w", out, err)
	}
	if !force {
		// Link fails atomically if out appeared meanwhile; fall back to
		// check-then-rename on filesystems without hard links.
		err := os.Link(tmpName, out)
		if err == nil {
			return n, nil
		}
		if os.IsExist(err) {
			return 0, existsErr
		}
		if _, err := os.Lstat(out); err == nil {
			return 0, existsErr
		}
	}
	if err := os.Rename(tmpName, out); err != nil {
		return 0, fmt.Errorf("write %s: %w", out, err)
	}
	return n, nil
}

// filenameFromResp pulls the attachment filename out of a
// Content-Disposition header, returning "" if absent/unparseable.
func filenameFromResp(cd string) string {
	if cd == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(cd)
	if err != nil {
		return ""
	}
	return params["filename"]
}

// Schedule flags shared between `addon-backup schedule` and the
// no-arg `addon-backup unschedule` (which is just `schedule
// --schedule=""`).
var (
	addonBackupSchedule      string
	addonBackupRetentionDays int
	addonBackupBucket        string
)

var addonBackupScheduleCmd = &cobra.Command{
	Use:   "schedule <project> <addon>",
	Short: "Set a recurring backup schedule for an addon",
	Long: `Configure the per-addon backup CronJob. Schedule is a 5-field
cron expression (UTC). RetentionDays controls how long old objects
stay in S3 — 0 means keep forever (the chart's prune step skips).
Pass --schedule="" to disable scheduled backups (chart drops the
CronJob entirely; existing S3 objects stay). "kuso addon-backup
unschedule" does the same thing.

--bucket overrides the instance-wide backup bucket for this addon
only; pass --bucket="" to clear it. Endpoint, region and credentials
still come from the instance backup settings, so the configured IAM
principal must be able to write to the bucket you name.

This requires admin S3 credentials configured at /settings/backups
(or via PUT /api/admin/backup-settings).`,
	Example: `  kuso addon-backup schedule myproj db --schedule "0 3 * * *" --retention 14
  kuso addon-backup schedule myproj db --schedule ""    # same as: kuso addon-backup unschedule myproj db
  kuso addon-backup schedule myproj db --bucket myproj-backups`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.UpdateAddonRequest{Backup: &kusoApi.UpdateAddonBackup{}}
		if cmd.Flags().Changed("schedule") {
			s := addonBackupSchedule
			req.Backup.Schedule = &s
		}
		if cmd.Flags().Changed("retention") {
			r := addonBackupRetentionDays
			req.Backup.RetentionDays = &r
		}
		if cmd.Flags().Changed("bucket") {
			b := addonBackupBucket
			req.Backup.Bucket = &b
		}
		if req.Backup.Schedule == nil && req.Backup.RetentionDays == nil && req.Backup.Bucket == nil {
			return fmt.Errorf("pass --schedule, --retention and/or --bucket")
		}
		resp, err := api.UpdateAddon(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		if req.Backup.Schedule != nil && *req.Backup.Schedule == "" {
			fmt.Printf("backup schedule disabled on %s/%s\n", args[0], args[1])
		} else {
			fmt.Printf("backup schedule updated on %s/%s\n", args[0], args[1])
		}
		return nil
	},
}

var addonBackupUnscheduleYes bool

var addonBackupUnscheduleCmd = &cobra.Command{
	Use:     "unschedule <project> <addon>",
	Aliases: []string{"disable"},
	Short:   "Disable scheduled backups for an addon (keeps existing S3 objects)",
	Long: `Disable scheduled backups for an addon. Same as
kuso addon-backup schedule <project> <addon> --schedule "". Existing S3
objects are kept, but no new backups are taken, so it asks for
confirmation; pass --yes to skip it.`,
	Example: "  kuso addon-backup unschedule myproj db",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(addonBackupUnscheduleYes, fmt.Sprintf(
			"Stop scheduled backups of %s/%s? No new backups are taken until you re-schedule.", args[0], args[1])); err != nil {
			return err
		}
		empty := ""
		req := kusoApi.UpdateAddonRequest{
			Backup: &kusoApi.UpdateAddonBackup{Schedule: &empty},
		}
		resp, err := api.UpdateAddon(args[0], args[1], req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Printf("backup schedule disabled on %s/%s\n", args[0], args[1])
		return nil
	},
}

var addonBackupExemptUndo bool

var addonBackupExemptCmd = &cobra.Command{
	Use:   "exempt <project> <addon>",
	Short: "Mark an addon as not needing backups, so backup health stops listing it",
	Long: `Mark an addon whose data needs no backup (scratch, a test database,
rebuildable analytics). Backup health then stops listing it as a gap.
A schedule that is set keeps running. Caches (redis, valkey), mailpit and
environment copies are left out already. --undo lists it again.`,
	Example: "  kuso addon-backup exempt beacon beacon-clickhouse\n  kuso addon-backup exempt beacon beacon-clickhouse --undo",
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		exempt := !addonBackupExemptUndo
		resp, err := api.UpdateAddon(args[0], args[1], kusoApi.UpdateAddonRequest{Backup: &kusoApi.UpdateAddonBackup{Exempt: &exempt}})
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		if exempt {
			fmt.Printf("%s/%s marked as not needing backups\n", args[0], args[1])
		} else {
			fmt.Printf("%s/%s is listed in backup health again\n", args[0], args[1])
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(addonBackupCmd)
	addonBackupCmd.AddCommand(addonBackupExemptCmd)
	addonBackupExemptCmd.Flags().BoolVar(&addonBackupExemptUndo, "undo", false, "list the addon in backup health again")
	addonBackupCmd.AddCommand(addonBackupListCmd)
	addonBackupListCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")
	addonBackupCmd.AddCommand(addonBackupRestoreCmd)
	addonBackupRestoreCmd.Flags().StringVar(&addonBackupRestoreInto, "into", "", "destination addon (empty = restore in-place, DESTRUCTIVE)")
	addonBackupRestoreCmd.Flags().StringVar(&addonBackupRestoreConfirm, "confirm", "", "echo the destination addon name (the addon, or --into) to acknowledge the overwrite")
	addonBackupRestoreCmd.Flags().BoolVar(&addonBackupRestoreReplace, "replace", false, "postgres: drop everything in the destination database first, in the same transaction")
	addonBackupRestoreCmd.Flags().BoolVar(&addonBackupRestoreAllowUnverified, "allow-unverified", false, "restore a backup that has no checksum manifest (taken before manifests existed)")
	addonBackupRestoreCmd.Flags().BoolVar(&addonBackupRestoreSkipSnapshot, "skip-snapshot", false, "don't back up the destination before overwriting it")
	addonBackupCmd.AddCommand(addonBackupDownloadCmd)
	// Long-only --file for the destination; -o/--output is retired here
	// (it used to mean the FILE while meaning the FORMAT everywhere
	// else, so `-o json` wrote a file named "json").
	addonBackupDownloadCmd.Flags().StringVar(&addonBackupDownloadOutput, "file", "", "output file (default: name from server, e.g. <project>-<addon>-<ts>.sql.gz)")
	addonBackupDownloadCmd.Flags().StringVarP(&addonBackupDownloadLegacyOutput, "output", "o", "", "retired — use --file (elsewhere -o selects the output format)")
	addonBackupDownloadCmd.Flags().BoolVar(&addonBackupDownloadForce, "force", false, "overwrite the output file if it already exists")
	addonBackupDownloadCmd.Flags().StringVar(&addonBackupDownloadKey, "key", "", "download this stored backup (from 'addon-backup list') instead of a fresh dump")
	addonBackupCmd.AddCommand(addonBackupRunCmd)
	addonBackupCmd.AddCommand(addonBackupScheduleCmd)
	addonBackupScheduleCmd.Flags().StringVar(&addonBackupSchedule, "schedule", "", "5-field cron expression (UTC); empty disables")
	addonBackupScheduleCmd.Flags().IntVar(&addonBackupRetentionDays, "retention", 14, "delete S3 objects older than N days; 0 = keep forever")
	addonBackupScheduleCmd.Flags().StringVar(&addonBackupBucket, "bucket", "", "override the instance-wide backup bucket for this addon; empty clears")
	addonBackupCmd.AddCommand(addonBackupUnscheduleCmd)
	addonBackupUnscheduleCmd.Flags().BoolVarP(&addonBackupUnscheduleYes, "yes", "y", false, "skip the confirmation prompt")
}

// backupScheduleWait is how often and how many times `addon-backup run`
// asks again while a schedule set a moment ago is not on the cluster yet.
var (
	backupScheduleWait  = 3 * time.Second
	backupScheduleTries = 30
)

// runAddonBackupOnceScheduled starts the backup, waiting out the 409 the
// server answers straight after `addon-backup schedule`: a script that
// didn't retry went on without a backup.
func runAddonBackupOnceScheduled(cmd *cobra.Command, project, addon string) (*resty.Response, error) {
	for try := 1; ; try++ {
		resp, err := api.RunAddonBackup(project, addon)
		if err != nil || resp.StatusCode() != http.StatusConflict || try >= backupScheduleTries ||
			!strings.Contains(string(resp.Body()), "schedule is being applied") {
			return resp, err
		}
		if try == 1 {
			fmt.Fprintln(cmd.ErrOrStderr(), "the backup schedule is still being set up on the cluster; waiting for it (up to 90s)")
		}
		time.Sleep(backupScheduleWait)
	}
}

var addonBackupRunCmd = &cobra.Command{
	Use:   "run <project> <addon>",
	Short: "Run the addon's scheduled backup now",
	Long: `Start the addon's scheduled backup immediately (the same job its cron
schedule runs), writing a dump to the configured bucket. Needs a backup
schedule ('addon-backup schedule'). --wait blocks until it ends.`,
	Example: `  kuso addon-backup run myproj db --wait`,
	Args:    cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := runAddonBackupOnceScheduled(cmd, args[0], args[1])
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("run backup: %w", err)
		}
		var out struct {
			Job string `json:"job"`
		}
		_ = json.Unmarshal(resp.Body(), &out)
		if addonBackupRunOutput != "json" {
			fmt.Printf("backup started for %s/%s (job %s)\n", args[0], args[1], out.Job)
		}
		run := jobRun{Name: out.Job, Kind: "backup", Trigger: "manual", Phase: "Running"}
		if addonBackupRunWait {
			if run, err = waitAddonJob(args[0], args[1], out.Job, addonBackupWaitTimeout); err != nil {
				return err
			}
		}
		if addonBackupRunOutput == "json" {
			if err := jsonOut(run); err != nil {
				return err
			}
		}
		if !addonBackupRunWait {
			if addonBackupRunOutput != "json" {
				fmt.Printf("  follow it: kuso addon-backup status %s %s %s\n", args[0], args[1], out.Job)
			}
			return nil
		}
		if err := run.failure("backup job"); err != nil {
			return err
		}
		if addonBackupRunOutput != "json" {
			fmt.Println("backup finished")
		}
		return nil
	},
}
