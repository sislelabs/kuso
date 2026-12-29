// Credential recovery for addons.
//
// Background: the kusoaddon helm chart's password-reuse logic
// (lookup the existing conn secret, reuse its password, fallback to
// randAlphaNum) has a known race — if the conn secret is ever
// missing or empty during a reconcile, the chart generates a fresh
// random password while the on-disk pgdata is locked to the
// password from initdb. After that point, services authenticate
// fine (they read POSTGRES_PASSWORD from the env at boot time) but
// the conn secret holds a different value, breaking the SQL console
// and any client that re-reads the secret.
//
// RepairPassword resyncs the database-side password to whatever is
// currently in the conn secret. We can't connect via SQL because
// auth fails — so we exec into the pod as the postgres OS user and
// use psql with `local trust` (which the upstream image enables for
// the unix socket). Then ALTER USER kuso PASSWORD '<conn-secret-pw>'.

package addons

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"

	"kuso/server/internal/addonop"
)

// RepairPassword is Repair for callers that only need to know it worked.
func (s *Service) RepairPassword(ctx context.Context, project, name string) error {
	_, err := s.Repair(ctx, project, name)
	return err
}

// Repair makes an addon's Secrets and its datastore agree again, for every
// kind: lost Secrets are put back (recover_secrets.go), an external or
// instance-shared conn Secret is written anew, and a datastore that keeps
// its own copy of the password is set to the one in the conn Secret.
// Idempotent: harmless on a healthy addon.
//
// A rotation that was cut off is finished instead, whichever side it had
// reached.
func (s *Service) Repair(ctx context.Context, project, name string) (*RepairResult, error) {
	ns := s.nsFor(ctx, project)
	fqn := addonCRName(project, name)
	addon, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
		}
		return nil, fmt.Errorf("get addon: %w", err)
	}
	// Self-guard ownership: a pre-qualified name can resolve to a sibling
	// project's CR when project names overlap. Guarded inside the Service
	// method — previewdb.go calls RepairPassword directly (bypassing the
	// HTTP handler precheck), so the ownership rule must live here, not
	// only in the handler.
	if !addonOwnedByProject(addon, project) {
		return nil, fmt.Errorf("%w: addon %s/%s", ErrNotFound, project, name)
	}
	ctx, cancel := detachedChange(ctx, dbChangeBudget)
	defer cancel()
	switch {
	case addon.Spec.External != nil:
		if err := s.ResyncExternal(ctx, project, name, nil); err != nil {
			return nil, err
		}
		return (&RepairResult{}).say("the connection Secret matches its source"), nil
	case addon.Spec.UseInstanceAddon != "":
		if err := s.ResyncInstanceAddon(ctx, project, name); err != nil {
			return nil, err
		}
		return (&RepairResult{}).say("the connection Secret matches the shared server"), nil
	}

	lock, err := addonop.For(s.Kube).Lock(ctx, ns, fqn, addonop.Rotate, dbChangeBudget+credentialLeaseSlack)
	if err != nil {
		return nil, opConflict(err)
	}
	defer lock.Release(ctx)
	ctx = lock.Holding(ctx)
	res, err := s.recoverSecrets(ctx, ns, addon)
	if err != nil {
		return nil, err
	}
	userKey, passKey, inPlace := passwordKeys(addon.Spec.Kind)
	if !inPlace {
		if res.restart || (addon.Spec.Kind != "mongodb" && s.podsDisagree(ctx, ns, fqn, addon.Spec)) {
			if err := s.restartAddonPods(ctx, ns, fqn); err != nil {
				return nil, err
			}
			return res.say("the addon is restarting to read its password"), nil
		}
		if !res.any() {
			return res.say("no Secret is missing"), nil
		}
		return res.say(""), nil
	}
	generated := len(res.Generated) > 0
	ch, err := s.beginCredentialChange(ctx, ns, fqn, credentialKindDB, addon, dbChangeBudget, func() (map[string][]byte, error) {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecretName(fqn), metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("read conn secret: %w", err)
		}
		pw := sec.Data[passKey]
		if len(sec.Data[userKey]) == 0 || len(pw) == 0 {
			return nil, fmt.Errorf("%w: conn secret missing user or password", ErrInvalid)
		}
		data := map[string][]byte{credKeyNew: pw, credKeyOld: pw}
		if generated {
			data[credKeyPending] = []byte("true")
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	if _, err = s.applyDBPassword(ctx, ch, addon, ns); err != nil {
		if generated {
			slog.WarnContext(ctx, "addons: set the rebuilt password", "addon", ns+"/"+fqn, "err", err)
			return res.say("the database has not taken the new password yet; kuso retries every minute, and the addon is usable once it has"), nil
		}
		if res.any() {
			return res.say("the database could not be reached to check the password (it may still be starting); run this again if logins fail"), nil
		}
		return nil, err
	}

	return res.say("the database accepts the password in " + connSecretName(fqn)), nil
}

// execInPod runs argv in the named container of pod ns/name and
// returns (stdout, stderr, err). No stdin. Used for one-shot admin
// commands — not a long-running shell. argv ends up in the API server's audit
// log and the pod's process list: a secret goes through execInPodStdin.
func (s *Service) execInPod(ctx context.Context, ns, podName, container string, argv []string) (string, string, error) {
	if s.execFn != nil {
		return s.execFn(ctx, ns, podName, container, argv)
	}
	return s.streamExec(ctx, ns, podName, container, argv, nil)
}

// execInPodStdin is execInPod with stdin sent over the exec stream.
func (s *Service) execInPodStdin(ctx context.Context, ns, podName, container string, argv []string, stdin string) (string, string, error) {
	if s.execStdinFn != nil {
		return s.execStdinFn(ctx, ns, podName, container, argv, stdin)
	}
	return s.streamExec(ctx, ns, podName, container, argv, strings.NewReader(stdin))
}

func (s *Service) streamExec(ctx context.Context, ns, podName, container string, argv []string, stdin io.Reader) (string, string, error) {
	req := s.Kube.Clientset.CoreV1().RESTClient().
		Post().
		Resource("pods").
		Name(podName).
		Namespace(ns).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   argv,
			Stdin:     stdin != nil,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(s.Kube.Config, "POST", req.URL())
	if err != nil {
		return "", "", fmt.Errorf("new executor: %w", err)
	}
	var stdout, stderr bytes.Buffer
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:  stdin,
		Stdout: &stdout,
		Stderr: &stderr,
	})
	return stdout.String(), stderr.String(), err
}

// pinnedSearchPath goes to env(1) ahead of a superuser psql: whoever may
// create in the public schema must not get their functions or operators run by
// the superuser.
const pinnedSearchPath = "PGOPTIONS=-c search_path=pg_catalog"

// postgresExecTarget resolves the pod and psql user for admin commands on
// a postgres addon. A StatefulSet addon runs in <addon>-0 as the superuser
// its image bootstrapped (podSuperuser). An HA addon is a CloudNativePG cluster: pods are
// <addon>-1..N, the writable one is labelled cnpg.io/instanceRole=primary
// (and moves on failover), and local socket auth maps to the postgres
// superuser, not the app role.
func (s *Service) postgresExecTarget(ctx context.Context, ns, fqn, connUser string) (pod, psqlUser string, err error) {
	pods := s.Kube.Clientset.CoreV1().Pods(ns)
	if p, gerr := pods.Get(ctx, fqn+"-0", metav1.GetOptions{}); gerr == nil {
		return fqn + "-0", podSuperuser(p, connUser), nil
	}
	list, lerr := pods.List(ctx, metav1.ListOptions{
		LabelSelector: "cnpg.io/cluster=" + fqn + ",cnpg.io/instanceRole=primary",
	})
	if lerr != nil {
		return "", "", fmt.Errorf("find postgres primary for %s/%s: %w", ns, fqn, lerr)
	}
	if len(list.Items) == 0 {
		return "", "", fmt.Errorf("no running postgres pod for addon %s/%s", ns, fqn)
	}
	return list.Items[0].Name, "postgres", nil
}

// podSuperuser is the role the postgres image bootstrapped as: the conn
// user on legacy addons, `postgres` on appRole addons, where the conn user
// cannot create the browser role or alter other roles.
func podSuperuser(p *corev1.Pod, connUser string) string {
	for _, c := range p.Spec.Containers {
		if c.Name != "postgres" {
			continue
		}
		for _, e := range c.Env {
			if e.Name == "POSTGRES_USER" && e.Value != "" && e.ValueFrom == nil {
				return e.Value
			}
		}
	}
	return connUser
}
