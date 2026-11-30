package kube

import (
	"encoding/json"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// AnnotationBackupOwner, on an addon or environment that replaced an earlier
// object of the same identity, says whose backups it takes over. Written only
// where that identity is proven: a reattach within one project, a re-added
// instance database, or a cluster state restore that re-created the project.
// Retention never prunes what was only inherited; an adopt does that.
const AnnotationBackupOwner = "kuso.sislelabs.com/backup-owner"

// BackupOwner is which backups of an object's prefix are its own: those taken
// at or after Since, and all of them when the prefix's marker names a UID.
type BackupOwner struct {
	UIDs  []types.UID `json:"uids,omitempty"`
	Since time.Time   `json:"since"`
}

// BackupOwnerOf is o's own lifetime plus what it inherited.
func BackupOwnerOf(o metav1.Object) BackupOwner {
	own := BackupOwner{Since: o.GetCreationTimestamp().Time}
	if uid := o.GetUID(); uid != "" {
		own.UIDs = []types.UID{uid}
	}
	var prev BackupOwner
	raw := o.GetAnnotations()[AnnotationBackupOwner]
	if raw == "" || json.Unmarshal([]byte(raw), &prev) != nil || prev.Since.IsZero() {
		return own
	}
	if prev.Since.Before(own.Since) {
		own.Since = prev.Since
	}
	for _, uid := range prev.UIDs {
		if uid != "" && !slices.Contains(own.UIDs, uid) {
			own.UIDs = append(own.UIDs, uid)
		}
	}
	return own
}

// Claims reports whether a prefix marker naming uid is this owner's.
func (b BackupOwner) Claims(uid string) bool {
	return uid != "" && slices.Contains(b.UIDs, types.UID(uid))
}

// Annotation is b as the value of AnnotationBackupOwner, "" when it says
// nothing.
func (b BackupOwner) Annotation() string {
	if b.Since.IsZero() {
		return ""
	}
	b.Since = b.Since.UTC()
	raw, err := json.Marshal(b)
	if err != nil {
		return ""
	}
	return string(raw)
}
