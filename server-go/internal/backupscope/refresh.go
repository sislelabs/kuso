package backupscope

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"kuso/server/internal/kube"
)

// Interval is how often the refresher looks at every project's key.
const Interval = time.Hour

// Disabled reports KUSO_BACKUP_SCOPED_KEYS=off: no keys are minted, and
// minted ones go back to the instance key.
func Disabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("KUSO_BACKUP_SCOPED_KEYS")), "off")
}

// Refresher keeps every project's minted key current. Run it on one
// replica (leader election): each tick is idempotent.
type Refresher struct {
	Kube *kube.Client
	// Mint is Minter.Mint.
	Mint   func(ctx context.Context, s Settings, project string, buckets []string) (kube.MintedBackupCredential, error)
	Off    bool
	Now    func() time.Time
	Logger *slog.Logger
}

// Report is one tick: projects by the key their backup pods use.
type Report struct {
	Minted, Shared, Waiting []string
	// Err is why the last project that fell back to the instance key did.
	Err error
}

func (r *Refresher) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		rep, err := r.RefreshOnce(ctx)
		if err != nil {
			r.Logger.Warn("backup keys: refresh", "err", err)
		}
		if rep.Err != nil {
			r.Logger.Warn("backup keys: some projects use the instance key", "projects", rep.Shared, "err", rep.Err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RefreshOnce mints a key for every project that has none, or whose key
// is past half its life or was minted for other settings, once all its
// backup readers pass session tokens. A project whose key can't be
// minted and has run out goes back to the instance key: backups that run
// beat a key that is merely too broad. Projects with a key an admin set
// are left alone.
func (r *Refresher) RefreshOnce(ctx context.Context) (Report, error) {
	var rep Report
	data, err := r.Kube.BackupSettings(ctx)
	if errors.Is(err, kube.ErrBackupNotConfigured) {
		return rep, nil
	}
	if err != nil {
		return rep, err
	}
	s := SettingsOf(data)
	admin, err := r.Kube.ListScopedBackupCredentials(ctx)
	if err != nil {
		return rep, err
	}
	projects, err := r.Kube.ListKusoProjects(ctx, kube.ServerSANamespace)
	if err != nil {
		return rep, err
	}
	// One project's Secret that can't be read or written keeps only that
	// project from a fresh key.
	var errs []error
	for i := range projects {
		p := &projects[i]
		if slices.ContainsFunc(admin, func(c kube.ScopedBackupCredential) bool { return c.Project == p.Name }) {
			continue
		}
		if err := r.refreshProject(ctx, s, p, &rep); err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", p.Name, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return rep, errors.Join(errs...)
}

func (r *Refresher) refreshProject(ctx context.Context, s Settings, p *kube.KusoProject, rep *Report) error {
	cur, err := r.Kube.MintedBackupCredentialOf(ctx, p.Name)
	if err != nil {
		return err
	}
	if r.Off {
		if cur != nil {
			if err := r.Kube.DropMintedBackupCredential(ctx, p.Name); err != nil {
				return err
			}
		}
		return nil
	}
	ns := p.Spec.Namespace
	if ns == "" {
		ns = kube.ServerSANamespace
	}
	buckets, err := r.buckets(ctx, ns, p.Name, s.Bucket)
	if err != nil {
		return err
	}
	scope := ScopeOf(s, buckets)
	t := time.Now()
	if r.Now != nil {
		t = r.Now()
	}
	if cur != nil && cur.Scope == scope && t.Before(cur.Issued.Add(cur.Expires.Sub(cur.Issued)/2)) {
		rep.Minted = append(rep.Minted, p.Name)
		return nil
	}
	ready, err := r.Kube.BackupReadersTakeSessionToken(ctx, ns, p.Name)
	if err != nil {
		return err
	}
	if !ready {
		rep.Waiting = append(rep.Waiting, p.Name)
		return nil
	}
	cred, merr := r.Mint(ctx, s, p.Name, buckets)
	if merr == nil {
		if err := r.Kube.WriteMintedBackupSecret(ctx, p.Name, cred); err != nil {
			return err
		}
		if err := r.Kube.SyncBackupSecretCopy(ctx, ns); err != nil {
			r.Logger.Warn("backup keys: drop the instance key's copy", "namespace", ns, "err", err)
		}
		rep.Minted = append(rep.Minted, p.Name)
		return nil
	}
	rep.Err = merr
	// Still good for an hour: try again next tick.
	if cur != nil && cur.Scope == scope && t.Add(time.Hour).Before(cur.Expires) {
		rep.Minted = append(rep.Minted, p.Name)
		return nil
	}
	if cur != nil {
		if err := r.Kube.DropMintedBackupCredential(ctx, p.Name); err != nil {
			return err
		}
	}
	rep.Shared = append(rep.Shared, p.Name)
	return nil
}

// buckets are where project's backups go: the instance bucket and any
// bucket one of its addons names.
func (r *Refresher) buckets(ctx context.Context, ns, project, instance string) ([]string, error) {
	out := []string{instance}
	addons, err := r.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, err
	}
	for i := range addons {
		if b := addons[i].BackupBucket(instance); b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out, nil
}
