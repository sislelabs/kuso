package platformdrift

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"

	"kuso/server/internal/kube"
	"kuso/server/internal/version"
)

// ReportConfigMap holds the latest Report. The updater Job reads it after
// rolling the server (build/updater/entrypoint.sh).
const ReportConfigMap = "kuso-platform-manifests"

// Report is what ReportConfigMap carries under "report".
type Report struct {
	ServerVersion string    `json:"serverVersion"`
	CheckedAt     time.Time `json:"checkedAt"`
	// Behind lists objects that need a manual apply, one line each.
	Behind []string `json:"behind"`
	Items  []Item   `json:"items"`
}

// Run brings the backup CronJob up to date and publishes the report once.
// Leader-only.
func Run(ctx context.Context, kc *kube.Client, ns string, logger *slog.Logger) {
	if changed, err := DeliverBackupCronJob(ctx, kc, ns); err != nil {
		logger.Warn("platform manifests: backup CronJob not updated", "err", err)
	} else if changed {
		logger.Info("platform manifests: backup CronJob updated to the shipped version")
	}
	items, err := Check(ctx, kc, ns)
	if err != nil {
		logger.Error("platform manifests: check", "err", err)
		return
	}
	r := Report{ServerVersion: version.Version(), CheckedAt: time.Now().UTC(), Behind: []string{}, Items: items}
	for _, it := range items {
		if it.State == StateOutdated {
			r.Behind = append(r.Behind, fmt.Sprintf("%s/%s (deploy/%s)", it.Kind, it.Name, it.File))
			logger.Warn("platform manifest is older than this release; apply it by hand", "file", "deploy/"+it.File,
				"kind", it.Kind, "name", it.Name, "fields", strings.Join(it.Fields, ", "))
		}
	}
	if err := publish(ctx, kc, ns, r); err != nil {
		logger.Warn("platform manifests: publish report", "err", err)
	}
}

func publish(ctx context.Context, kc *kube.Client, ns string, r Report) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ReportConfigMap, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"}},
		Data: map[string]string{"report": string(raw)},
	}
	api := kc.Clientset.CoreV1().ConfigMaps(ns)
	if _, err = api.Update(ctx, cm, metav1.UpdateOptions{}); apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, cm, metav1.CreateOptions{})
	}
	return err
}

// DeliverBackupCronJob updates an installed control-plane backup CronJob to
// the shipped one. Sizing, placement, schedule and anything added by hand
// are kept; a hand-edited script, image or env is left alone with an error,
// since half of one version and half of another may not work together.
func DeliverBackupCronJob(ctx context.Context, kc *kube.Client, ns string) (bool, error) {
	ms, err := loadShipped()
	if err != nil {
		return false, err
	}
	var shipped map[string]any
	for _, m := range ms {
		if m.obj.GetKind() == "CronJob" && m.obj.GetName() == backupCronJob {
			shipped = m.obj.DeepCopy().Object
		}
	}
	if shipped == nil {
		return false, fmt.Errorf("deploy has no %s CronJob", backupCronJob)
	}
	_ = unstructured.SetNestedField(shipped, ns, "metadata", "namespace")
	cj, err := kc.Clientset.BatchV1().CronJobs(ns).Get(ctx, backupCronJob, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	live, err := toMap(cj)
	if err != nil {
		return false, err
	}
	base := baseOf(live)
	if base == nil {
		if len(diff(shipped["spec"], nil, live["spec"])) == 0 {
			return false, nil
		}
		return false, fmt.Errorf("it was not created with kubectl apply, so edits can't be told from an older version; apply deploy/postgres-backup.yaml")
	}
	if len(diff(shipped["spec"], base["spec"], live["spec"])) == 0 {
		return false, nil
	}
	if edited := handEdited(shipped, base, live); len(edited) > 0 {
		return false, fmt.Errorf("edited by hand (%s); apply deploy/postgres-backup.yaml", strings.Join(edited, ", "))
	}

	modified := (&unstructured.Unstructured{Object: shipped}).DeepCopy().Object
	keepTuning(modified, base, live)
	applied, err := json.Marshal(shipped)
	if err != nil {
		return false, err
	}
	_ = unstructured.SetNestedField(modified, string(applied), "metadata", "annotations", lastApplied)
	// Refused if anyone changes the object in between.
	_ = unstructured.SetNestedField(modified, cj.ResourceVersion, "metadata", "resourceVersion")

	patch, err := threeWay(base, modified, live)
	if err != nil {
		return false, err
	}
	_, err = kc.Clientset.BatchV1().CronJobs(ns).Patch(ctx, backupCronJob, types.StrategicMergePatchType, patch, metav1.PatchOptions{FieldManager: "kuso-server"})
	return err == nil, err
}

func threeWay(base, modified, live map[string]any) ([]byte, error) {
	var raws [3][]byte
	for i, o := range []map[string]any{base, modified, live} {
		raw, err := json.Marshal(o)
		if err != nil {
			return nil, err
		}
		raws[i] = raw
	}
	meta, err := strategicpatch.NewPatchMetaFromStruct(batchv1.CronJob{})
	if err != nil {
		return nil, err
	}
	return strategicpatch.CreateThreeWayMergePatch(raws[0], raws[1], raws[2], meta, true)
}

// handEdited lists the non-tuning fields whose live value is neither the
// shipped one nor the last applied one.
func handEdited(shipped, base, live map[string]any) []string {
	s, b, l := flatten(shipped["spec"]), flatten(base["spec"]), flatten(live["spec"])
	var out []string
	for _, m := range []map[string]string{s, b} {
		for p := range m {
			sv, inS := s[p]
			bv, inB := b[p]
			lv, inL := l[p]
			switch {
			case tunable.MatchString(p), isEmptyOf(l, p, sv), isEmptyOf(l, p, bv):
			case inS == inL && same(p, sv, lv), inB == inL && same(p, bv, lv):
			default:
				if path := strings.TrimPrefix(p, "."); !contains(out, path) {
					out = append(out, path)
				}
			}
		}
	}
	return out
}

func isEmptyOf(l map[string]string, path, value string) bool {
	return value == emptyObject && hasPrefix(l, path)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var (
	specTuning = []string{"schedule", "suspend", "timeZone", "startingDeadlineSeconds", "successfulJobsHistoryLimit", "failedJobsHistoryLimit"}
	podTuning  = []string{"nodeSelector", "affinity", "tolerations", "topologySpreadConstraints"}
	podPath    = []string{"spec", "jobTemplate", "spec", "template", "spec"}
)

// keepTuning copies every tuning field an operator changed from live into
// modified, so the merge leaves it alone.
func keepTuning(modified, base, live map[string]any) {
	for _, f := range specTuning {
		keep(sub(modified, "spec"), sub(base, "spec"), sub(live, "spec"), f)
	}
	mp, bp, lp := sub(modified, podPath...), sub(base, podPath...), sub(live, podPath...)
	for _, f := range podTuning {
		keep(mp, bp, lp, f)
	}
	for _, list := range []string{"initContainers", "containers"} {
		for _, mc := range named(mp[list]) {
			name, _ := mc["name"].(string)
			bc, lc := byName(bp[list], name), byName(lp[list], name)
			if lc != nil {
				keep(mc, bc, lc, "resources")
				// Keep the digest install.sh pinned on the same tag.
				want, _ := mc["image"].(string)
				if have, _ := lc["image"].(string); sameImage(want, have) {
					mc["image"] = have
				}
			}
		}
	}
}

func keep(modified, base, live map[string]any, field string) {
	if modified == nil || live == nil {
		return
	}
	lv, inLive := live[field]
	bv, inBase := base[field]
	if inLive == inBase && equalTuning(field, bv, lv) {
		return
	}
	if inLive {
		modified[field] = lv
	} else {
		delete(modified, field)
	}
}

func equalTuning(field string, a, b any) bool {
	fa, fb := flatten(a), flatten(b)
	if len(fa) != len(fb) {
		return false
	}
	for p, v := range fa {
		w, ok := fb[p]
		if !ok || !same("."+field+p, v, w) {
			return false
		}
	}
	return reflect.TypeOf(a) == reflect.TypeOf(b)
}

func sub(m map[string]any, path ...string) map[string]any {
	for _, k := range path {
		m, _ = m[k].(map[string]any)
	}
	return m
}

func named(v any) []map[string]any {
	list, _ := v.([]any)
	var out []map[string]any
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func byName(v any, name string) map[string]any {
	for _, m := range named(v) {
		if m["name"] == name {
			return m
		}
	}
	return nil
}
