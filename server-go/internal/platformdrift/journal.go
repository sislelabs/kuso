package platformdrift

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

const (
	// journalConfigMap remembers a delivery until its gate has passed, so
	// that the next leader can finish it or put the old state back.
	journalConfigMap = "kuso-platform-delivery"
	// requestConfigMap carries people's answers to the leader.
	requestConfigMap = "kuso-upgrade-request"
)

type recordState string

const (
	recordApplying recordState = "applying"
	recordFailed   recordState = "failed"
	recordSkipped  recordState = "skipped"
	// recordWaiting: Reason says for what; Started is since when.
	recordWaiting recordState = "waiting"
)

type record struct {
	State   recordState `json:"state"`
	Version string      `json:"version"`
	Hash    string      `json:"hash"`
	Started time.Time   `json:"started"`
	Reason  string      `json:"reason,omitempty"`
	Changes []change    `json:"changes,omitempty"`
}

// change is one object's state before and after, packed.
type change struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Answer is what somebody decided about a conflict or a failed update.
type Answer string

const (
	KeepMine    Answer = "keep-mine"
	TakeRelease Answer = "take-release"
	Retry       Answer = "retry"
)

type answer struct {
	Answer Answer `json:"answer"`
	// Release is the hash of what was decided about; a release that changes
	// the object again asks again.
	Release string    `json:"release"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

var (
	ErrUnknownObject = errors.New("no such platform object")
	ErrNothingToDo   = errors.New("nothing to resolve")
	ErrBadAnswer     = errors.New("invalid answer")
)

func readJournal(ctx context.Context, kc *kube.Client, ns string) (map[string]record, error) {
	return readEntries[record](ctx, kc, ns, journalConfigMap)
}

func readAnswers(ctx context.Context, kc *kube.Client, ns string) (map[string]answer, error) {
	return readEntries[answer](ctx, kc, ns, requestConfigMap)
}

func readEntries[T any](ctx context.Context, kc *kube.Client, ns, name string) (map[string]T, error) {
	cm, err := kc.Clientset.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return map[string]T{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]T{}
	for k, raw := range cm.Data {
		var v T
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, fmt.Errorf("ConfigMap %s, %s: %w", name, k, err)
		}
		out[k] = v
	}
	return out, nil
}

// writeEntry stores v under key, or removes the keys when v is nil.
func writeEntry(ctx context.Context, kc *kube.Client, ns, name string, v any, keys ...string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	api := kc.Clientset.CoreV1().ConfigMaps(ns)
	return kube.RetryOnError(kube.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		cm, err := api.Get(ctx, name, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		if missing {
			if v == nil {
				return nil
			}
			cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"}}}
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		changed := false
		for _, k := range keys {
			if _, ok := cm.Data[k]; v == nil && ok {
				delete(cm.Data, k)
				changed = true
			} else if v != nil {
				cm.Data[k] = string(raw)
				changed = true
			}
		}
		switch {
		case !changed:
			return nil
		case missing:
			_, err = api.Create(ctx, cm, metav1.CreateOptions{})
		default:
			_, err = api.Update(ctx, cm, metav1.UpdateOptions{})
		}
		return err
	})
}

func pack(obj map[string]any) (string, error) {
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write(raw); err != nil {
		return "", err
	}
	if err := z.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

func unpack(s string) (map[string]any, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if raw, err = io.ReadAll(z); err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(raw, &out)
}

// Resolve records an answer about ref ("configmap/kuso-prometheus-config").
// The leader acts on it within seconds.
func Resolve(ctx context.Context, kc *kube.Client, ns, ref string, a Answer, by string) error {
	if a != KeepMine && a != TakeRelease && a != Retry {
		return fmt.Errorf("%w: use %s, %s or %s", ErrBadAnswer, KeepMine, TakeRelease, Retry)
	}
	if disabled() {
		return fmt.Errorf("%w: %s is set on kuso-server, so kuso doesn't update platform objects", ErrNothingToDo, disabledEnv)
	}
	units, err := plan(ctx, kc, ns)
	if err != nil {
		return err
	}
	for _, u := range units {
		for _, o := range u.objs {
			if !strings.EqualFold(o.id(), ref) {
				continue
			}
			ans := answer{Answer: a, Release: o.hash, By: by, At: time.Now().UTC()}
			switch {
			case u.state == StateFailed || u.state == StateEdited && a == Retry && len(u.lead().fields) > 0:
				if a == TakeRelease {
					return fmt.Errorf("%w: updating %s failed; use %s or %s", ErrBadAnswer, u.lead().id(), Retry, KeepMine)
				}
				ans.Release = u.hash()
				return writeEntry(ctx, kc, ns, requestConfigMap, ans, u.lead().key())
			case len(o.conflicts) > 0 && u.state == StateConflict:
				if a == Retry {
					return fmt.Errorf("%w: %s changed on both sides; use %s or %s", ErrBadAnswer, o.id(), KeepMine, TakeRelease)
				}
				return writeEntry(ctx, kc, ns, requestConfigMap, ans, o.key())
			}
			return fmt.Errorf("%w: %s has no conflict and no failed update", ErrNothingToDo, o.id())
		}
	}
	return fmt.Errorf("%w: %s (kuso updates the Deployments, CronJobs and ConfigMaps it installed in namespace %s)", ErrUnknownObject, ref, ns)
}
