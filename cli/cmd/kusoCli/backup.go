package kusoCli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// backupSettingsFlags holds the settable fields of the S3 backup
// config. Each is applied only when the corresponding flag was
// explicitly changed (cmd.Flags().Changed), so `set` is a
// read-modify-write that leaves untouched fields alone — the server
// wipes any field it receives, so we must resend the current values.
var (
	backupSetBucket    string
	backupSetEndpoint  string
	backupSetRegion    string
	backupSetAccessKey string
	backupSetSecretKey string
	backupSetAllowHTTP bool
)

// `kuso backup` — pull a gzipped pg_dump of the live kuso server's
// metadata DB to a local file. Server runs pg_dump in-process,
// streams gzip down. Admin-only.
//
// `kuso restore` — POST a backup file to /api/admin/restore. The
// server stashes the dump in a kube Secret, spawns a one-shot Job
// that pipes it through psql, and (on success) auto-rolls
// kuso-server so every replica drops its stale connection state.
// Pre-v0.9.38 the user had to do that rollout manually with kubectl;
// the server does it now.

var (
	backupOutput string
	// backupLegacyOutput backs the retired -o/--output shorthand. On
	// ~59 other commands -o selects the output FORMAT (json/table); on
	// this command it historically named the destination FILE, so
	// `kuso backup -o json` silently wrote a file literally named
	// "json". Passing it now errors and points at --file.
	backupLegacyOutput string
	restoreNoWait      bool
	restoreWait        time.Duration
	restoreYes         bool
	restoreKeyFile     string
)

// rejectRetiredOutputFlag is the shared refusal for `kuso backup` and
// `kuso addon-backup download`, the only two commands where -o/--output
// used to mean the destination FILE instead of the output format. Both
// meanings are dead here: the file meaning moved to --file, and there is
// no json/table rendering (the commands write a gzipped archive).
func rejectRetiredOutputFlag(cmdName, value string) error {
	if value == "json" || value == "table" {
		return fmt.Errorf("%s writes a gzipped archive and has no %s rendering — -o/--output is retired on this command because it used to name the destination FILE (so '-o %s' created a file literally named %q); use --file <path> to choose the destination", cmdName, value, value, value)
	}
	return fmt.Errorf("-o/--output no longer names the destination file on %s (on every other command -o selects the output format); use --file %s instead", cmdName, value)
}

var backupCmd = &cobra.Command{
	Use:   "backup",
	Args:  cobra.NoArgs,
	Short: "Download a gzipped pg_dump of the kuso server DB",
	Long: `Streams /api/admin/backup as gzipped pg_dump SQL and writes it to
--file (default: kuso-backup-<timestamp>.sql.gz in the current dir).

Admin role required. The dump contains user creds, SSH keys, and
audit logs: treat the output like a credential. It holds no CRs or kube
Secrets; those are in ` + "`kuso backup state`" + `. To restore:

    kuso restore <file>`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Check the retired flag BEFORE the login gate so the guidance is
		// reachable even when the immediate failure would be auth.
		if cmd.Flags().Changed("output") {
			return rejectRetiredOutputFlag("kuso backup", backupLegacyOutput)
		}
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		out := backupOutput
		if out == "" {
			out = fmt.Sprintf("kuso-backup-%s.sql.gz", time.Now().UTC().Format("20060102T150405Z"))
		}
		resp, err := api.Download("/api/admin/backup")
		if err != nil {
			return fmt.Errorf("download: %w", err)
		}
		if resp.StatusCode() == 404 {
			resp.RawBody().Close()
			return fmt.Errorf("backup endpoint not available on this server (404)")
		}
		if err := downloadRespErr(resp, nil); err != nil {
			return err
		}
		defer resp.RawBody().Close()
		// force=true keeps this command's overwrite behaviour; the
		// verification is what's new — a failed server-side pg_dump
		// must not leave a success-looking file behind.
		n, err := writeVerifiedBackup(out, resp.RawBody(), responseTrailer(resp), true)
		if err != nil {
			return err
		}
		fmt.Printf("wrote %d bytes to %s\n", n, out)
		return nil
	},
}

var restoreCmd = &cobra.Command{
	Use:   "restore <file>",
	Short: "Upload a pg_dump backup to the kuso server (auto-rolls kuso-server)",
	Long: `Uploads <file> via POST /api/admin/restore. Server spawns a Job
that pipes the dump through psql; on success it auto-triggers a
rolling restart of kuso-server so every replica drops stale connection
state. Pre-v0.9.38 the rollout was a manual step; it's automatic now.

By default we poll until the Job completes (or --wait timeout); pass
--no-wait to return immediately with the Job name (useful in CI when
you want to fire-and-forget and check status separately).`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		if err := confirmDestructive(restoreYes,
			fmt.Sprintf("This OVERWRITES the current kuso control-plane database with %s and auto-rolls kuso-server. Continue?", args[0])); err != nil {
			return err
		}
		f, err := os.Open(args[0])
		if err != nil {
			return fmt.Errorf("open %s: %w", args[0], err)
		}
		defer f.Close()
		body, err := io.ReadAll(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", args[0], err)
		}
		// Cheap shape check — gzipped pg_dump starts with the gzip
		// magic bytes 1f 8b. Saves a confusing server-side error for
		// the obvious mistake of pointing this at a plain .sql.
		// Scheduled control-plane dumps are encrypted ("Salted__"); the
		// server decrypts them with its key, or with --key-file.
		encrypted := bytes.HasPrefix(body, []byte("Salted__"))
		if !encrypted && (len(body) < 2 || body[0] != 0x1f || body[1] != 0x8b) {
			return fmt.Errorf("%s does not look like a gzipped pg_dump (use the file produced by `kuso backup`)", args[0])
		}
		headers := map[string]string{}
		if restoreKeyFile != "" {
			k, err := os.ReadFile(restoreKeyFile)
			if err != nil {
				return fmt.Errorf("read %s: %w", restoreKeyFile, err)
			}
			headers["X-Kuso-Backup-Key"] = strings.TrimSpace(string(k))
		}
		resp, err := api.RawPostWithHeaders("/api/admin/restore", body, "application/gzip", headers)
		if err != nil {
			return fmt.Errorf("upload: %w", err)
		}
		if resp.StatusCode() == 404 {
			return fmt.Errorf("restore endpoint not available on this server (404)")
		}
		if resp.StatusCode() >= 300 {
			return checkRespErr(resp, nil)
		}
		var ack struct {
			JobName    string `json:"jobName"`
			SecretName string `json:"secretName"`
			StatusURL  string `json:"statusUrl"`
			Hint       string `json:"hint"`
		}
		if err := json.Unmarshal(resp.Body(), &ack); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		fmt.Printf("restore submitted: job=%s\n", ack.JobName)
		if restoreNoWait {
			fmt.Printf("  poll: kuso restore status %s\n", ack.JobName)
			return nil
		}
		fmt.Println("  waiting for completion (use --no-wait to skip)…")
		return waitForRestore(ack.StatusURL, ack.JobName, restoreWait)
	},
}

var restoreStatusCmd = &cobra.Command{
	Use:   "status <jobName>",
	Short: "Poll a running restore Job",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		path := "/api/admin/restore/" + args[0]
		resp, err := api.RawGet(path)
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("status: %w", err)
		}
		fmt.Println(string(resp.Body()))
		return nil
	},
}

var restorePollEvery = 3 * time.Second

// waitForRestore polls statusURL until phase=Succeeded or Failed
// (or the deadline), printing one line per state change.
func waitForRestore(statusURL, jobName string, deadline time.Duration) error {
	if deadline <= 0 {
		deadline = 10 * time.Minute
	}
	stop := time.Now().Add(deadline)
	lastPhase := ""
	for time.Now().Before(stop) {
		resp, err := api.RawGet(statusURL)
		if err != nil {
			// Transient — keep going.
			time.Sleep(restorePollEvery)
			continue
		}
		// The restore takes the database from under kuso-server, so a 5xx
		// meanwhile says nothing about it.
		if resp.StatusCode() >= 500 {
			time.Sleep(restorePollEvery)
			continue
		}
		if resp.StatusCode() >= 300 {
			return fmt.Errorf("restore status: %w", checkRespErr(resp, nil))
		}
		var st struct {
			Phase            string `json:"phase"`
			RolloutTriggered bool   `json:"rolloutTriggered"`
			RolloutError     string `json:"rolloutError"`
		}
		if err := json.Unmarshal(resp.Body(), &st); err != nil {
			return fmt.Errorf("decode status: %w", err)
		}
		if st.Phase != lastPhase {
			fmt.Printf("  phase=%s\n", st.Phase)
			lastPhase = st.Phase
		}
		switch st.Phase {
		case "Succeeded":
			if st.RolloutError != "" {
				return fmt.Errorf("restore Job succeeded but rollout failed: %s\n  manual step: kubectl -n kuso rollout restart deploy/kuso-server", st.RolloutError)
			}
			fmt.Println("  ✓ restore complete; kuso-server rollout triggered")
			return nil
		case "Failed":
			return fmt.Errorf("restore Job failed — check `kubectl -n kuso logs job/%s`", jobName)
		}
		time.Sleep(restorePollEvery)
	}
	return fmt.Errorf("timed out waiting for Job %s; poll with `kuso restore status %s`", jobName, jobName)
}

// ---------- backup settings / health / db-stats (admin) ----------

// backupSettingsCmd groups the S3 off-cluster backup config.
var backupSettingsCmd = &cobra.Command{
	Use:   "settings",
	Short: "Read/write the off-cluster S3 backup settings (admin)",
}

var backupSettingsGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show the S3 backup settings (secret access key is never returned)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RawGet("/api/admin/backup-settings")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("get backup settings: %w", err)
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		switch backupSettingsOutput {
		case "json":
			return jsonOut(out)
		case "table", "":
			renderBackupSettings(cmd.OutOrStdout(), out)
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", backupSettingsOutput)
		}
	},
}

var backupSettingsSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Update S3 backup settings (read-modify-write; only changed flags are overwritten)",
	Long: `Update the off-cluster S3 backup config. Reads the current settings,
overlays only the flags you pass, and PUTs the merged object back — so
unset flags keep their existing values instead of being wiped.

bucket, endpoint and access-key-id are required by the server on first
save; secret-access-key is required the first time and preserved
server-side on subsequent saves if omitted.`,
	Args: cobra.NoArgs,
	Example: `  kuso backup settings set --bucket my-backups --endpoint https://s3.example.com --region auto --access-key-id AKIA... --secret-access-key ...
  kuso backup settings set --region us-east-1`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		// Read current settings so PUT (which replaces the whole object)
		// doesn't wipe fields the user didn't touch.
		resp, err := api.RawGet("/api/admin/backup-settings")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("read current settings: %w", err)
		}
		// Decode into a plain map so we round-trip whatever the server
		// sends (drops the read-only hasSecret field on write, which the
		// server ignores anyway). The server never returns
		// secretAccessKey, so it stays absent unless --secret-access-key
		// is passed.
		body := map[string]any{}
		if err := json.Unmarshal(resp.Body(), &body); err != nil {
			return fmt.Errorf("decode current settings: %w", err)
		}
		// hasSecret is a read-only view field; don't send it back.
		delete(body, "hasSecret")
		if cmd.Flags().Changed("bucket") {
			body["bucket"] = backupSetBucket
		}
		if cmd.Flags().Changed("endpoint") {
			body["endpoint"] = backupSetEndpoint
		}
		if cmd.Flags().Changed("region") {
			body["region"] = backupSetRegion
		}
		if cmd.Flags().Changed("access-key-id") {
			body["accessKeyId"] = backupSetAccessKey
		}
		if cmd.Flags().Changed("secret-access-key") {
			body["secretAccessKey"] = backupSetSecretKey
		}
		if cmd.Flags().Changed("allow-insecure-http") {
			body["allowInsecureHttp"] = backupSetAllowHTTP
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode settings: %w", err)
		}
		putResp, err := api.RawPut("/api/admin/backup-settings", raw, "application/json")
		if err := checkRespErr(putResp, err); err != nil {
			return fmt.Errorf("put backup settings: %w", err)
		}
		fmt.Println("backup settings updated")
		return nil
	},
}

var backupHealthCmd = &cobra.Command{
	Use:   "health",
	Short: "Show whether the control-plane DB is actually being backed up off-cluster (admin)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RawGet("/api/admin/backup-health?refresh=true")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("backup health: %w", err)
		}
		switch backupHealthOutput {
		case "json":
			var out map[string]any
			if err := json.Unmarshal(resp.Body(), &out); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			return jsonOut(out)
		case "table", "":
			var h backupHealthView
			if err := json.Unmarshal(resp.Body(), &h); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			renderBackupHealth(cmd.OutOrStdout(), h)
			return nil
		default:
			return fmt.Errorf("unsupported output format %q", backupHealthOutput)
		}
	},
}

var backupDBStatsCmd = &cobra.Command{
	Use:   "db-stats",
	Short: "Show control-plane Postgres pool + migration stats (admin)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		resp, err := api.RawGet("/api/admin/db/stats")
		if err := checkRespErr(resp, err); err != nil {
			return fmt.Errorf("db stats: %w", err)
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Body(), &out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		return jsonOut(out)
	},
}

func init() {
	rootCmd.AddCommand(backupCmd)
	// --file is deliberately long-only: -f collides with the --follow
	// convention elsewhere, and -o is the format/file trap being removed.
	backupCmd.Flags().StringVar(&backupOutput, "file", "", "destination file (default: kuso-backup-<timestamp>.sql.gz)")
	// Retired: kept registered so old invocations get an explanation
	// instead of writing a file named "json" (or an unknown-flag error).
	backupCmd.Flags().StringVarP(&backupLegacyOutput, "output", "o", "", "retired — use --file (elsewhere -o selects the output format)")

	// backup settings / health / db-stats
	backupCmd.AddCommand(backupSettingsCmd)
	backupSettingsCmd.AddCommand(backupSettingsGetCmd)
	backupSettingsCmd.AddCommand(backupSettingsSetCmd)
	backupSettingsSetCmd.Flags().StringVar(&backupSetBucket, "bucket", "", "S3 bucket name")
	backupSettingsSetCmd.Flags().StringVar(&backupSetEndpoint, "endpoint", "", "S3 endpoint URL")
	backupSettingsSetCmd.Flags().StringVar(&backupSetRegion, "region", "", "S3 region (default: auto)")
	backupSettingsSetCmd.Flags().StringVar(&backupSetAccessKey, "access-key-id", "", "S3 access key ID")
	backupSettingsSetCmd.Flags().StringVar(&backupSetSecretKey, "secret-access-key", "", "S3 secret access key (preserved server-side if omitted after first save)")
	backupSettingsSetCmd.Flags().BoolVar(&backupSetAllowHTTP, "allow-insecure-http", false, "accept an http:// endpoint (backups then travel unencrypted)")
	backupCmd.AddCommand(backupHealthCmd)
	backupHealthCmd.Flags().StringVarP(&backupHealthOutput, "output", "o", "table", "output format: table|json")
	backupSettingsGetCmd.Flags().StringVarP(&backupSettingsOutput, "output", "o", "table", "output format: table|json")
	backupCmd.AddCommand(backupDBStatsCmd)
	rootCmd.AddCommand(restoreCmd)
	restoreCmd.Flags().BoolVarP(&restoreYes, "yes", "y", false, "skip the overwrite confirmation prompt")
	restoreCmd.Flags().StringVar(&restoreKeyFile, "key-file", "", "file holding the control-plane backup key (the kuso-controlplane-backup-key entry of an exported key bundle), to decrypt a dump taken on another cluster")
	restoreCmd.Flags().BoolVar(&restoreNoWait, "no-wait", false, "return immediately after submitting; don't poll the Job")
	restoreCmd.Flags().DurationVar(&restoreWait, "wait", 10*time.Minute, "max time to wait for the Job (used with default polling)")
	restoreCmd.AddCommand(restoreStatusCmd)
}
