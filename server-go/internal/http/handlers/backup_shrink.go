package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"kuso/server/internal/backuphealth"
	"kuso/server/internal/db"
)

// A dump of an emptied database is a good dump: backups stay green while
// retention removes the last full one. shrunkBackup notices.

const (
	shrunkBackupsSetting = "backup.shrunk"
	backupSizeEvery      = 6 * time.Hour
	// shrinkFloor: below it, half the size is a few rows.
	shrinkFloor = 10 << 20
	// shrinkLookback is how many earlier backups the newest is compared
	// with: a week of nightly ones, so the warning outlasts the first night.
	shrinkLookback = 7
	// snapshotPages bounds adding up a snapshot of many files (1000 a page).
	snapshotPages = 20
)

// ShrunkBackup is an addon whose newest backup is under half the size of a
// recent one.
type ShrunkBackup struct {
	Project    string    `json:"project"`
	Addon      string    `json:"addon"` // CR name
	Key        string    `json:"key"`
	Bytes      int64     `json:"bytes"`
	When       time.Time `json:"when"`
	WasKey     string    `json:"wasKey"`
	WasBytes   int64     `json:"wasBytes"`
	WasTakenAt time.Time `json:"wasTakenAt"`
}

// shrunkBackup compares the newest backup with the biggest of the ones just
// before it. items are newest first; sizes of 0 are unknown.
func shrunkBackup(items []BackupObject) (ShrunkBackup, bool) {
	items = primaryBackups(items)
	if len(items) < 2 || items[0].Size == 0 {
		return ShrunkBackup{}, false
	}
	now, was := items[0], items[1]
	for _, o := range items[2:min(len(items), shrinkLookback+1)] {
		if o.Size > was.Size {
			was = o
		}
	}
	return ShrunkBackup{Key: now.Key, Bytes: now.Size, When: now.When, WasKey: was.Key, WasBytes: was.Size, WasTakenAt: was.When},
		was.Size > shrinkFloor && now.Size < was.Size/2
}

// checkSizes compares every addon's newest backup with the ones before it and
// stores those that shrank.
func (s *RestoreTester) checkSizes(ctx context.Context) error {
	h := s.Backups
	rows, _ := backuphealth.ComputeAddons(ctx, h.Kube, h.Namespace)
	found := []ShrunkBackup{}
	var errs []error
	for _, r := range rows {
		if !hasBackup(r) {
			continue
		}
		items, err := s.listBackups(ctx, r.Project, r.Addon)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		items = primaryBackups(items)
		items = items[:min(len(items), shrinkLookback+1)]
		if err := h.sizeSnapshots(ctx, r.Project, r.Addon, items); err != nil {
			errs = append(errs, err)
			continue
		}
		if b, ok := shrunkBackup(items); ok {
			b.Project, b.Addon = r.Project, r.Addon
			found = append(found, b)
		}
	}
	raw, err := json.Marshal(found)
	if err != nil {
		return err
	}
	return errors.Join(append(errs, h.DB.SetSetting(ctx, shrunkBackupsSetting, string(raw), "system"))...)
}

// sizeSnapshots fills in the size of backups that are a set of files rather
// than one: what the manifest says, else the files added up when each
// snapshot is a full copy. Others stay unknown.
func (h *BackupsHandler) sizeSnapshots(ctx context.Context, project, addon string, items []BackupObject) error {
	var cli volumeS3
	bucket := ""
	for i := range items {
		if items[i].Size > 0 || !strings.HasSuffix(items[i].Key, "/") {
			continue
		}
		if cli == nil {
			cr, _, err := h.ownedAddon(ctx, project, addon)
			if err != nil {
				return err
			}
			if cli, bucket, err = h.volumeStore(ctx); err != nil {
				return err
			}
			bucket = cr.BackupBucket(bucket)
		}
		size, err := snapshotBytes(ctx, cli, bucket, items[i].Key)
		if err != nil {
			return fmt.Errorf("size of %s: %w", items[i].Key, err)
		}
		items[i].Size = size
	}
	return nil
}

func snapshotBytes(ctx context.Context, cli volumeS3, bucket, snap string) (int64, error) {
	obj, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(snap + s3SnapshotManifest)})
	if isS3NotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer obj.Body.Close()
	var m struct {
		PayloadKind string `json:"payloadKind"`
		Bytes       int64  `json:"bytes"`
	}
	if err := json.NewDecoder(obj.Body).Decode(&m); err != nil {
		return 0, nil
	}
	if m.Bytes > 0 || m.PayloadKind != "s3-snapshot" {
		return m.Bytes, nil
	}
	var sum int64
	p := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(snap)})
	for n := 0; p.HasMorePages(); n++ {
		if n == snapshotPages {
			return 0, nil
		}
		page, err := p.NextPage(ctx)
		if err != nil {
			return 0, err
		}
		for _, o := range page.Contents {
			sum += aws.ToInt64(o.Size)
		}
	}
	return sum, nil
}

// shrunkBackups reads what checkSizes found last.
func shrunkBackups(ctx context.Context, d *db.DB) ([]ShrunkBackup, error) {
	raw, err := d.GetSetting(ctx, shrunkBackupsSetting)
	if err != nil || raw == "" {
		return nil, err
	}
	var out []ShrunkBackup
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("%s: %w", shrunkBackupsSetting, err)
	}
	return out, nil
}
