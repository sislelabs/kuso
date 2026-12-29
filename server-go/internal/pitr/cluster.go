package pitr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/httpx"
	"kuso/server/internal/kube"
	"kuso/server/internal/s3compat"
)

// ArchiverName is the archiver Deployment (and its Secret) of an addon.
func ArchiverName(addonCR string) string { return addonCR + "-wal" }

// InstanceProject holds the shared instance database server.
const InstanceProject = "kuso-instance"

// Unsupported says why an addon can't use point-in-time recovery, "" when
// it can. Mirrors the render conditions in templates/postgres-pitr.yaml.
func Unsupported(a *kube.KusoAddon) string {
	switch {
	case a.Spec.Kind != "postgres":
		return "point-in-time recovery supports postgres addons only (this is " + a.Spec.Kind + ")"
	case a.Spec.External != nil && (a.Spec.External.SecretName != "" || len(a.Spec.External.SecretKeys) > 0):
		return "this is an external database; use its provider's point-in-time recovery"
	case a.Spec.UseInstanceAddon != "":
		return "this database lives on the shared instance server, which point-in-time recovery does not cover"
	case a.Spec.Project == InstanceProject || a.Labels[kube.LabelProject] == InstanceProject:
		return "point-in-time recovery does not cover the shared instance server"
	}
	if m := Major(a); m < 16 || m > 18 {
		return fmt.Sprintf("point-in-time recovery needs Postgres 16, 17 or 18 (this addon runs %q)", a.Spec.Version)
	}
	return ""
}

var majorRe = regexp.MustCompile(`^\d+`)

// Major is the Postgres major the chart runs for a ("" renders 16).
func Major(a *kube.KusoAddon) int {
	if a.Spec.Version == "" {
		return 16
	}
	n, _ := strconv.Atoi(majorRe.FindString(a.Spec.Version))
	return n
}

// ErrNotConfigured: the instance has no backup storage.
var ErrNotConfigured = errors.New("backup storage is not configured")

// OpenStore opens a's archive bucket with the instance backup settings.
func OpenStore(ctx context.Context, kc *kube.Client, homeNS string, a *kube.KusoAddon) (Store, error) {
	sec, err := kc.Clientset.CoreV1().Secrets(homeNS).Get(ctx, kube.BackupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Store{}, ErrNotConfigured
	}
	if err != nil {
		return Store{}, fmt.Errorf("read backup settings: %w", err)
	}
	bucket := a.BackupBucket(string(sec.Data["bucket"]))
	if bucket == "" || len(sec.Data["endpoint"]) == 0 {
		return Store{}, ErrNotConfigured
	}
	region := string(sec.Data["region"])
	if region == "" {
		region = "auto"
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(string(sec.Data["accessKeyId"]), string(sec.Data["secretAccessKey"]), "")),
		awsconfig.WithHTTPClient(httpx.SSRFSafeClient(0)))
	if err != nil {
		return Store{}, fmt.Errorf("backup storage client: %w", err)
	}
	return Store{Bucket: bucket, Client: s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(string(sec.Data["endpoint"]))
		o.UsePathStyle = true
	}, s3compat.Checksums)}, nil
}

// ownsFrom decides which generations are cr's: those started in its
// lifetime, or all of them when the prefix's owner marker names it (an
// adopted archive). Same rule as backup dumps.
func (s Store) ownsFrom(ctx context.Context, project string, cr *kube.KusoAddon) (func(time.Time) bool, error) {
	var rec struct {
		AddonUID string `json:"addonUID"`
	}
	if _, err := s.getJSON(ctx, project+"/"+cr.Name+"/.kuso-owner.json", &rec); err != nil {
		return nil, err
	}
	owner := kube.BackupOwnerOf(cr)
	claimed := owner.Claims(rec.AddonUID)
	since := owner.Since.Add(-2 * time.Minute)
	return func(t time.Time) bool { return claimed || !t.Before(since) }, nil
}

// LoadAddon reads cr's own archive.
func (s Store) LoadAddon(ctx context.Context, project string, cr *kube.KusoAddon) (*Archive, error) {
	owns, err := s.ownsFrom(ctx, project, cr)
	if err != nil {
		return nil, err
	}
	return s.Load(ctx, Prefix(project, cr.Name), owns)
}

// DatabaseState reads the addon's Postgres pod, an HA one's primary.
func DatabaseState(ctx context.Context, kc *kube.Client, ns string, cr *kube.KusoAddon) (Database, error) {
	var p *corev1.Pod
	if cr.Spec.HA {
		list, err := kc.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "cnpg.io/cluster=" + cr.Name + ",cnpg.io/instanceRole=primary"})
		if err != nil {
			return Database{}, fmt.Errorf("find the primary: %w", err)
		}
		if len(list.Items) == 0 {
			return Database{}, nil
		}
		p = &list.Items[0]
	} else {
		var err error
		p, err = kc.Clientset.CoreV1().Pods(ns).Get(ctx, cr.Name+"-0", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return Database{}, nil
		}
		if err != nil {
			return Database{}, fmt.Errorf("read database pod: %w", err)
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return Database{ReadySince: c.LastTransitionTime.Time}, nil
		}
	}
	return Database{}, nil
}

// archivingSince is when the archiver Deployment was created; now when the
// operator hasn't rendered it yet but the addon was just enabled.
func archivingSince(ctx context.Context, kc *kube.Client, ns string, cr *kube.KusoAddon) (time.Time, error) {
	d, err := kc.Clientset.AppsV1().Deployments(ns).Get(ctx, ArchiverName(cr.Name), metav1.GetOptions{})
	if err == nil {
		return d.CreationTimestamp.Time, nil
	}
	if !apierrors.IsNotFound(err) {
		return time.Time{}, fmt.Errorf("read archiver: %w", err)
	}
	t, _ := time.Parse(time.RFC3339, cr.Annotations[EnabledAtAnnotation])
	return t, nil
}

// Annotations on the KusoAddon CR.
const (
	EnabledAtAnnotation = "kuso.sislelabs.com/pitr-enabled-at"
	// CleanupAnnotation: archiving was turned off and the role, slot and
	// pg_hba line still have to go.
	CleanupAnnotation = "kuso.sislelabs.com/pitr-cleanup"
	// RestoreResultAnnotation records how a restore ended (RestoreResult).
	RestoreResultAnnotation = "kuso.sislelabs.com/pitr-restore-result"
)

// Check loads cr's archive and judges it.
func Check(ctx context.Context, kc *kube.Client, homeNS, ns, project string, cr *kube.KusoAddon, now time.Time) (*Archive, Verdict, error) {
	st, err := OpenStore(ctx, kc, homeNS, cr)
	if errors.Is(err, ErrNotConfigured) {
		return &Archive{}, Verdict{State: StateFailed, Detail: err.Error() + ", so nothing is archived"}, nil
	}
	if err != nil {
		return nil, Verdict{}, err
	}
	arch, err := st.LoadAddon(ctx, project, cr)
	if err != nil {
		return nil, Verdict{}, err
	}
	if !cr.PITREnabled() {
		return arch, Verdict{State: StateOff, Healthy: true}, nil
	}
	db, err := DatabaseState(ctx, kc, ns, cr)
	if err != nil {
		return nil, Verdict{}, err
	}
	since, err := archivingSince(ctx, kc, ns, cr)
	if err != nil {
		return nil, Verdict{}, err
	}
	return arch, Judge(arch, db, since, now), nil
}

// Restore phases.
const (
	RestoreRunning = "running"
	RestoreFailed  = "failed"
	RestoreDone    = "done"
)

// RestoreResult is how a restored addon's restore is going or ended.
type RestoreResult struct {
	Phase       string `json:"phase"`
	SourceAddon string `json:"sourceAddon"`
	TargetTime  string `json:"targetTime"`
	// RecoveredTo is the last transaction's commit time in the copy; empty
	// when no transaction was replayed.
	RecoveredTo string `json:"recoveredTo,omitempty"`
	// ReplayedToEnd: nothing was committed after the target yet.
	ReplayedToEnd bool   `json:"replayedToEnd,omitempty"`
	Message       string `json:"message,omitempty"`
}

// RestoreStatus reads how cr's restore is going from its init containers,
// or from the recorded result once it has ended. nil when cr wasn't
// created by a restore.
func RestoreStatus(ctx context.Context, kc *kube.Client, ns string, cr *kube.KusoAddon) (*RestoreResult, error) {
	rf := cr.Spec.RestoreFrom
	if rf == nil {
		return nil, nil
	}
	res := RestoreResult{Phase: RestoreRunning, SourceAddon: rf.SourceAddon, TargetTime: rf.TargetTime}
	if rec := cr.Annotations[RestoreResultAnnotation]; rec != "" {
		var r RestoreResult
		if json.Unmarshal([]byte(rec), &r) == nil && r.Phase == RestoreDone {
			return &r, nil
		}
	}
	p, err := kc.Clientset.CoreV1().Pods(ns).Get(ctx, cr.Name+"-0", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		res.Message = "waiting for the pod"
		return &res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read restored pod: %w", err)
	}
	fromPod(p, &res)
	if res.Phase == RestoreDone && p.Labels[kube.LabelEgressPublic] != "" {
		// Not over until the copy has lost its internet access, so the
		// restart that takes doesn't come after a "done".
		res.Phase, res.Message = RestoreRunning, restoreSealing
	} else if res.Phase == RestoreDone && !podReady(p) {
		// "done" means it can be queried.
		res.Phase, res.Message = RestoreRunning, restoreStarting
		for _, c := range p.Status.ContainerStatuses {
			if w := c.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" && w.Reason != "ContainerCreating" {
				res.Message += ": " + strings.TrimSpace(w.Reason+" "+w.Message)
			}
		}
	}
	return &res, nil
}

const (
	restoreSealing  = "restored; restarting the copy without internet access"
	restoreStarting = "restored; the database is starting"
)

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func fromPod(p *corev1.Pod, res *RestoreResult) {
	for _, c := range p.Status.InitContainerStatuses {
		if !strings.HasPrefix(c.Name, "pitr-") {
			continue
		}
		if t := c.State.Terminated; t != nil && t.ExitCode == 0 {
			var done struct {
				Restored      string `json:"restored"`
				RecoveredTo   string `json:"recoveredTo"`
				ReplayedToEnd bool   `json:"replayedToEnd"`
			}
			if json.Unmarshal([]byte(t.Message), &done) == nil && done.Restored != "" {
				res.Phase, res.RecoveredTo, res.ReplayedToEnd, res.Message = RestoreDone, done.RecoveredTo, done.ReplayedToEnd, ""
				return
			}
			continue
		}
		last := c.State.Terminated
		if last == nil {
			last = c.LastTerminationState.Terminated
		}
		switch {
		case last != nil && last.ExitCode != 0 && c.State.Running == nil:
			res.Phase = RestoreFailed
			res.Message = last.Message
			if res.Message == "" {
				res.Message = fmt.Sprintf("%s exited %d; see its logs", c.Name, last.ExitCode)
			}
		case c.State.Running != nil:
			res.Message = map[bool]string{true: "downloading and verifying the base backup and WAL", false: "replaying WAL"}[strings.HasPrefix(c.Name, "pitr-fetch")]
		case c.State.Waiting != nil && c.State.Waiting.Reason != "" && c.State.Waiting.Reason != "PodInitializing":
			res.Message = strings.TrimSpace(c.State.Waiting.Reason + " " + c.State.Waiting.Message)
		default:
			continue
		}
		return
	}
}

// ArchiverGone reports whether neither the archiver Deployment nor a pod of
// it is left.
func ArchiverGone(ctx context.Context, kc *kube.Client, ns, addonCR string) (bool, error) {
	_, err := kc.Clientset.AppsV1().Deployments(ns).Get(ctx, ArchiverName(addonCR), metav1.GetOptions{})
	if err == nil {
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("read archiver: %w", err)
	}
	pods, err := kc.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "kuso.sislelabs.com/role=wal-archiver,kuso.sislelabs.com/addon=" + addonCR})
	if err != nil {
		return false, fmt.Errorf("list archiver pods: %w", err)
	}
	return len(pods.Items) == 0, nil
}
