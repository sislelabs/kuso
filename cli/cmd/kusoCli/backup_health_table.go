package kusoCli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/olekukonko/tablewriter"
)

// Per-command output vars: the shared outputFormat must only ever be
// bound with a "table" default (see output_format_test.go), and these
// commands used to be JSON-only.
var (
	backupHealthOutput   string
	backupSettingsOutput string
)

type backupJobStatus struct {
	Configured     bool   `json:"configured"`
	CronJobPresent bool   `json:"cronJobPresent"`
	Suspended      bool   `json:"suspended"`
	Schedule       string `json:"schedule"`
	LastSuccessAt  string `json:"lastSuccessAt"`
	LastFailureAt  string `json:"lastFailureAt"`
	Healthy        bool   `json:"healthy"`
	Detail         string `json:"detail"`
}

type backupHealthView struct {
	Backup     backupJobStatus `json:"backup"`
	RegistryGC backupJobStatus `json:"registryGC"`
	// nil from a server that has none, or that couldn't read its state.
	RegistryBackup *struct {
		backupJobStatus
		Enabled bool `json:"enabled"`
	} `json:"registryBackup"`
	AddonBackups []struct {
		Addon         string `json:"addon"`
		Project       string `json:"project"`
		Kind          string `json:"kind"`
		Schedule      string `json:"schedule"`
		Covered       bool   `json:"covered"`
		LastSuccessAt string `json:"lastSuccessAt"`
		Healthy       bool   `json:"healthy"`
		Unprotected   bool   `json:"unprotected"`
		Detail        string `json:"detail"`
		RestoreTest   *struct {
			At     time.Time `json:"at"`
			Status string    `json:"status"`
			Detail string    `json:"detail"`
		} `json:"restoreTest"`
	} `json:"addonBackups"`
	AddonBackupsComplete bool `json:"addonBackupsComplete"`
	// nil from a server that has none.
	RestoreTestsEnabled *bool `json:"restoreTestsEnabled"`
	ServiceVolumes      []struct {
		Service string   `json:"service"`
		Project string   `json:"project"`
		Volumes []string `json:"volumes"`
		Covered bool     `json:"covered"`
		Exempt  bool     `json:"exempt"`
		Detail  string   `json:"detail"`
		// Absent on servers that can't back volumes up.
		Items []struct {
			Volume        string `json:"volume"`
			Scheduled     bool   `json:"scheduled"`
			Schedule      string `json:"schedule"`
			Healthy       bool   `json:"healthy"`
			Unprotected   bool   `json:"unprotected"`
			LastSuccessAt string `json:"lastSuccessAt"`
			Detail        string `json:"detail"`
		} `json:"items"`
	} `json:"serviceVolumes"`
	ServiceVolumesComplete bool     `json:"serviceVolumesComplete"`
	BackupKeysUnexported   []string `json:"backupKeysUnexported"`
	CheckedAt              string   `json:"checkedAt"`
	// BackupKeys is absent on servers older than the key-health verdict.
	BackupKeys *struct {
		Healthy bool     `json:"healthy"`
		Overdue []string `json:"overdue"`
		Detail  string   `json:"detail"`
	} `json:"backupKeys"`
	Bucket *struct {
		Bucket           string   `json:"bucket"`
		InsecureEndpoint bool     `json:"insecureEndpoint"`
		Versioning       string   `json:"versioning"`
		ObjectLock       string   `json:"objectLock"`
		ExpiryRule       string   `json:"expiryRule"`
		ScopedProjects   []string `json:"scopedProjects"`
		Warnings         []string `json:"warnings"`
	} `json:"bucket"`
}

func healthWord(ok bool) string {
	if ok {
		return "ok"
	}
	return "FAILING"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func jobLine(w io.Writer, label string, s backupJobStatus) {
	fmt.Fprintf(w, "%s: %s  schedule=%s  last success=%s\n", label, healthWord(s.Healthy), orDash(s.Schedule), orDash(s.LastSuccessAt))
	if s.Detail != "" {
		fmt.Fprintf(w, "  %s\n", s.Detail)
	}
}

// renderBackupHealth prints the backup-health response as two status
// lines plus per-addon and per-volume tables.
func renderBackupHealth(w io.Writer, h backupHealthView) {
	if h.CheckedAt != "" {
		fmt.Fprintf(w, "checked %s\n", h.CheckedAt)
	}
	jobLine(w, "control-plane DB backup", h.Backup)
	jobLine(w, "registry GC", h.RegistryGC)
	if b := h.RegistryBackup; b != nil {
		if b.Enabled {
			jobLine(w, "registry backup", b.backupJobStatus)
		} else {
			fmt.Fprintf(w, "registry backup: off\n  %s\n", b.Detail)
		}
	}
	if b := h.Bucket; b != nil {
		scoped := "none"
		if len(b.ScopedProjects) > 0 {
			scoped = strings.Join(b.ScopedProjects, ", ")
		}
		fmt.Fprintf(w, "backup bucket %s: versioning=%s  object lock=%s  expiry rule=%s  plain http=%s  own-key projects=%s\n",
			b.Bucket, orDash(b.Versioning), orDash(b.ObjectLock), orDash(b.ExpiryRule), boolText(b.InsecureEndpoint), scoped)
		for _, warn := range b.Warnings {
			fmt.Fprintf(w, "  WARNING: %s\n", warn)
		}
	}

	fmt.Fprintln(w, "\naddon backups:")
	if len(h.AddonBackups) == 0 {
		fmt.Fprintln(w, "  none")
	} else {
		t := tablewriter.NewWriter(w)
		t.SetHeader([]string{"ADDON", "KIND", "SCHEDULE", "COVERED", "LAST SUCCESS", "RESTORE TEST", "HEALTH", "DETAIL"})
		for _, a := range h.AddonBackups {
			name := a.Addon
			if a.Project != "" {
				name = a.Project + "/" + strings.TrimPrefix(a.Addon, a.Project+"-")
			}
			health := healthWord(a.Healthy)
			if a.Healthy && a.Unprotected {
				health = "UNPROTECTED"
			}
			tested, detail := "-", a.Detail
			if rt := a.RestoreTest; rt != nil {
				tested = rt.Status + " " + rt.At.UTC().Format("2006-01-02")
				if rt.Status != "passed" && rt.Detail != "" {
					detail = strings.TrimSpace(detail + " Restore test: " + rt.Detail)
				}
			}
			t.Append([]string{name, a.Kind, orDash(a.Schedule), boolText(a.Covered), orDash(a.LastSuccessAt), tested, health, detail})
		}
		t.Render()
	}
	if !h.AddonBackupsComplete {
		fmt.Fprintln(w, "  (incomplete: a lookup failed, rows may be missing)")
	}
	if on := h.RestoreTestsEnabled; on != nil && !*on {
		fmt.Fprintln(w, "  nightly restore tests are off (turn on with: kuso backup restore-tests on)")
	}

	if len(h.ServiceVolumes) > 0 {
		fmt.Fprintln(w, "\nservice volumes:")
		t := tablewriter.NewWriter(w)
		t.SetHeader([]string{"SERVICE", "VOLUME", "SCHEDULE", "LAST SUCCESS", "HEALTH", "DETAIL"})
		for _, v := range h.ServiceVolumes {
			name := v.Service
			if v.Project != "" {
				name = v.Project + "/" + strings.TrimPrefix(v.Service, v.Project+"-")
			}
			if len(v.Items) == 0 {
				health := "UNPROTECTED"
				if v.Exempt {
					health = "clone"
				}
				t.Append([]string{name, strings.Join(v.Volumes, ", "), "-", "-", health, v.Detail})
			}
			for _, i := range v.Items {
				t.Append([]string{name, i.Volume, orDash(i.Schedule), orDash(i.LastSuccessAt), volumeHealthWord(i.Healthy, i.Unprotected, i.Scheduled), i.Detail})
			}
		}
		t.Render()
	}
	if !h.ServiceVolumesComplete {
		fmt.Fprintln(w, "  (service volume list incomplete: a lookup failed)")
	}
	if k := h.BackupKeys; k != nil && !k.Healthy {
		fmt.Fprintf(w, "\nbackup keys: FAILING\n  %s\n", k.Detail)
		return
	}
	if n := len(h.BackupKeysUnexported); n > 0 {
		fmt.Fprintf(w, "\nWARNING: %d backup encryption key(s) exist only in this cluster; if it is lost, those addons' encrypted dumps are unreadable.\n", n)
		fmt.Fprintln(w, "  Export them and store the file off-cluster: kuso backup keys export --file <path>")
		for _, k := range h.BackupKeysUnexported {
			fmt.Fprintln(w, "  - "+k)
		}
	}
}

// renderBackupSettings prints the S3 settings as key: value lines.
func renderBackupSettings(w io.Writer, s map[string]any) {
	for _, k := range []string{"bucket", "endpoint", "region", "accessKeyId"} {
		fmt.Fprintf(w, "%-18s %s\n", k+":", orDash(asString(s[k])))
	}
	secret := "not set"
	if b, _ := s["hasSecret"].(bool); b {
		secret = "set (not shown)"
	}
	fmt.Fprintf(w, "%-18s %s\n", "secretAccessKey:", secret)
	if b, _ := s["allowInsecureHttp"].(bool); b {
		fmt.Fprintf(w, "%-18s %s\n", "plain http:", "allowed (backups travel unencrypted)")
	}
}
