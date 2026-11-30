package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// restoreClaimTTL frees a claim whose server died inside a handler; no
// handler holding one runs this long.
const restoreClaimTTL = 2 * time.Minute

// claimRestore makes the caller the only one, on any replica, between asking
// whether a backup or restore of dest runs and creating its Job. Call release
// once the Job exists. ok is false, with the response written, otherwise.
func (h *BackupsHandler) claimRestore(ctx context.Context, w http.ResponseWriter, ns, dest string) (release func(), ok bool) {
	leases := h.Kube.Clientset.CoordinationV1().Leases(ns)
	now := metav1.NewMicroTime(time.Now())
	ttl := int32(restoreClaimTTL.Seconds())
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kuso-restore-" + dest, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"},
		},
		Spec: coordinationv1.LeaseSpec{AcquireTime: &now, LeaseDurationSeconds: &ttl},
	}
	got, err := leases.Create(ctx, lease, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		var cur *coordinationv1.Lease
		cur, err = leases.Get(ctx, lease.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && cur.Spec.AcquireTime != nil && time.Since(cur.Spec.AcquireTime.Time) < restoreClaimTTL) {
			writeErr(w, http.StatusConflict, fmt.Sprintf("another backup or restore of %s is being started", dest))
			return nil, false
		}
		if err == nil {
			lease.ResourceVersion = cur.ResourceVersion
			got, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		}
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
			writeErr(w, http.StatusConflict, fmt.Sprintf("another backup or restore of %s is being started", dest))
			return nil, false
		}
	}
	if apierrors.IsForbidden(err) {
		// A ClusterRole from before the lease rule must not block restores.
		slog.WarnContext(ctx, "restore: cannot claim, going on without; re-apply deploy/server-go.yaml", "err", err)
		return func() {}, true
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "claim restore: "+err.Error())
		return nil, false
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err := leases.Delete(ctx, got.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &got.UID, ResourceVersion: &got.ResourceVersion}})
		if err != nil && !apierrors.IsNotFound(err) {
			slog.WarnContext(ctx, "restore: drop claim; it runs out on its own", "lease", ns+"/"+got.Name, "err", err)
		}
	}, true
}
