package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

const (
	// AnnRunCommand is a run's command as it may be shown, credentials
	// masked (a JSON array). Set when spec.command names inputs instead.
	AnnRunCommand = "kuso.sislelabs.com/run-command"
	// annInputs marks a finished run whose record keeps no values.
	annInputs        = "kuso.sislelabs.com/run-inputs"
	inputsCleared    = "cleared"
	inputEnvPrefix   = "KUSO_RUN_INPUT_"
	inputsBatch      = 50
	labelRunInputsOf = "kuso.sislelabs.com/run-inputs-of"
)

// InputsSecretName holds what a caller typed into a run: --set-env values
// and the credentials in its command. It goes when the run ends. The suffix
// is one the KusoRun CRD lets an env var refer to.
func InputsSecretName(run string) string { return run + "-secrets" }

// inputs moves typed values out of a KusoRun's spec and into its Secret.
type inputs struct {
	secret string
	data   map[string][]byte
	// vars carry the values into the container; they come first, so later
	// ones can refer to them.
	vars []kube.KusoRunEnv
}

func newInputs(run string) *inputs {
	return &inputs{secret: InputsSecretName(run), data: map[string][]byte{}}
}

func (in *inputs) ref(key string) map[string]any {
	return map[string]any{"secretKeyRef": map[string]any{"name": in.secret, "key": key}}
}

// podRef matches what Kubernetes itself replaces in a command or a value:
// $$ (one dollar) and $(NAME).
var podRef = regexp.MustCompile(`\$\$|\$\([A-Za-z_][A-Za-z0-9_.-]*\)`)

// hide returns text with everything but its $(NAME) references replaced by
// references to inputs, so it still means the same in the pod.
func (in *inputs) hide(text string) string {
	var out strings.Builder
	var chunk strings.Builder
	flush := func() {
		if chunk.Len() == 0 {
			return
		}
		name := inputEnvPrefix + strconv.Itoa(len(in.vars))
		in.data[name] = []byte(chunk.String())
		in.vars = append(in.vars, kube.KusoRunEnv{Name: name, ValueFrom: in.ref(name)})
		out.WriteString("$(" + name + ")")
		chunk.Reset()
	}
	at := 0
	for _, m := range podRef.FindAllStringIndex(text, -1) {
		chunk.WriteString(text[at:m[0]])
		if tok := text[m[0]:m[1]]; tok == "$$" {
			chunk.WriteString("$")
		} else {
			flush()
			out.WriteString(tok)
		}
		at = m[1]
	}
	chunk.WriteString(text[at:])
	flush()
	return out.String()
}

// command is argv without its credentials.
func (in *inputs) command(argv []string) []string {
	out := slices.Clone(argv)
	for i, shown := range redact.Argv(argv) {
		if shown != argv[i] {
			out[i] = in.hide(argv[i])
		}
	}
	return out
}

// env replaces the values of the typed variables in vars, whatever they
// look like: a name says nothing about what a person puts in it.
func (in *inputs) env(vars []kube.KusoRunEnv, typed []EnvVar) []kube.KusoRunEnv {
	for i := range vars {
		if vars[i].Value == "" || !slices.ContainsFunc(typed, func(e EnvVar) bool { return e.Name == vars[i].Name }) {
			continue
		}
		if podRef.MatchString(vars[i].Value) {
			vars[i].Value = in.hide(vars[i].Value)
			continue
		}
		in.data[vars[i].Name] = []byte(vars[i].Value)
		vars[i] = kube.KusoRunEnv{Name: vars[i].Name, ValueFrom: in.ref(vars[i].Name)}
	}
	return append(slices.Clone(in.vars), vars...)
}

// write creates the Secret, owned by run.
func (in *inputs) write(ctx context.Context, s *Service, ns string, run *kube.KusoRun) error {
	if len(in.data) == 0 {
		return nil
	}
	ctrl := false
	_, err := s.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.secret,
			Namespace: ns,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "kuso-server", kube.LabelProject: run.Spec.Project, labelRunInputsOf: run.Name},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "application.kuso.sislelabs.com/v1alpha1", Kind: "KusoRun",
				Name: run.Name, UID: run.UID, Controller: &ctrl,
			}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: in.data,
	}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("store the run's values: %w", err)
	}
	return nil
}

// create makes run with its inputs; a run whose inputs can't be stored is
// taken back.
func (s *Service) createWithInputs(ctx context.Context, ns string, run *kube.KusoRun, in *inputs) (*kube.KusoRun, error) {
	out, err := s.Kube.CreateKusoRun(ctx, ns, run)
	if err != nil {
		return nil, err
	}
	if err := in.write(ctx, s, ns, out); err != nil {
		_ = s.Kube.DeleteKusoRun(context.WithoutCancel(ctx), ns, out.Name)
		return nil, err
	}
	return out, nil
}

// ShownCommand is the command to show for run.
func ShownCommand(run *kube.KusoRun) []string {
	var argv []string
	if raw := run.Annotations[AnnRunCommand]; raw != "" && json.Unmarshal([]byte(raw), &argv) == nil {
		return argv
	}
	return run.Spec.Command
}

// ShownEnv is run's variables without the ones that only carry inputs.
func ShownEnv(run *kube.KusoRun) []kube.KusoRunEnv {
	return slices.DeleteFunc(slices.Clone(run.Spec.Env), func(v kube.KusoRunEnv) bool { return strings.HasPrefix(v.Name, inputEnvPrefix) })
}

// blankedSpec is the merge patch for a finished run's spec: it runs nothing
// any more, so its record keeps names, not values.
func blankedSpec(run *kube.KusoRun) map[string]any {
	env := slices.Clone(run.Spec.Env)
	for i := range env {
		if env[i].Value != "" {
			env[i].Value = redact.Mask
		}
	}
	spec := map[string]any{"done": true, "command": redact.Argv(ShownCommand(run))}
	if len(env) > 0 {
		spec["env"] = env
	}
	return spec
}

func (s *Service) dropInputs(ctx context.Context, ns, run string) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	sec, err := secrets.Get(ctx, InputsSecretName(run), metav1.GetOptions{})
	if err == nil && sec.Labels[labelRunInputsOf] == run {
		err = secrets.Delete(ctx, sec.Name, metav1.DeleteOptions{})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("drop the run's values: %w", err)
	}
	return nil
}

// clearFinishedInputs takes the values out of finished runs that still hold
// them: those from before kuso kept typed ones in a Secret, and any whose
// end was cut short.
func (p *Poller) clearFinishedInputs(ctx context.Context, ns string, runs []kube.KusoRun, budget *int) {
	for i := range runs {
		r := &runs[i]
		if !isTerminal(r.Annotations[annRunPhase]) || r.DeletionTimestamp != nil || r.Annotations[annInputs] == inputsCleared {
			continue
		}
		if *budget <= 0 || ctx.Err() != nil {
			return
		}
		*budget--
		if err := p.clearInputs(ctx, ns, r); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			p.logger().Warn("runs: clear the values of a finished run", "run", r.Name, "ns", ns, "err", err)
		}
	}
}

func (p *Poller) clearInputs(ctx context.Context, ns string, r *kube.KusoRun) error {
	if err := p.Svc.dropInputs(ctx, ns, r.Name); err != nil {
		return err
	}
	// The run's Helm release records hold the same values. It renders nothing
	// any more, so the operator installs an empty release again after the
	// patch below.
	if r.Spec.Done && p.Svc.Kube.Clientset != nil {
		secrets := p.Svc.Kube.Clientset.CoreV1().Secrets(ns)
		old, err := secrets.List(ctx, metav1.ListOptions{FieldSelector: "type=helm.sh/release.v1", LabelSelector: kube.LabelSelector(map[string]string{"owner": "helm", "name": r.Name})})
		if err != nil {
			return fmt.Errorf("list its helm records: %w", err)
		}
		for i := range old.Items {
			if err := secrets.Delete(ctx, old.Items[i].Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("drop its helm records: %w", err)
			}
		}
	}
	raw, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": r.ResourceVersion, "annotations": map[string]any{annInputs: inputsCleared}},
		"spec":     blankedSpec(r),
	})
	if err != nil {
		return fmt.Errorf("encode patch: %w", err)
	}
	return p.patch(ctx, ns, r.Name, string(raw))
}
