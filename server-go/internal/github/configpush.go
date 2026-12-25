package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
	"kuso/server/internal/spec"
)

// configStatusContext is the commit status that tells a pusher what became
// of the kuso.yaml they pushed. No service can have this name.
const configStatusContext = kusoContextPrefix + "kuso.yml"

// configFileError is a fault in the pushed kuso.yaml itself. Whoever reads
// the commit can read the file, so its text may go on the commit.
type configFileError struct{ error }

func (e configFileError) Unwrap() error { return e.error }

// otherProjectError: the file names a project other than the one it was
// fetched for.
type otherProjectError struct{ file, repo string }

func (e otherProjectError) Error() string {
	return fmt.Sprintf("kuso.yaml project %q does not match repo's project %q", e.file, e.repo)
}

// configStepErrors are the changes of an apply that failed while the rest
// went through.
type configStepErrors []spec.StepError

func (e configStepErrors) Error() string {
	parts := make([]string, len(e))
	for i, s := range e {
		parts[i] = fmt.Sprintf("%s %s: %s", s.Op, s.Resource, s.Message)
	}
	return fmt.Sprintf("%d changes failed: %s", len(e), strings.Join(parts, "; "))
}

// configPush is a push to a project's default branch.
type configPush struct {
	installationID int64
	repoFullName   string
	branch, sha    string
	pusher         string
}

// applyConfigOnPush applies the kuso.yaml a push carries. A failure never
// stops the push's builds: it goes to the audit log and onto the commit.
func (d *Dispatcher) applyConfigOnPush(ctx context.Context, proj *kube.KusoProject, all []kube.KusoProject, svcs []unstructured.Unstructured, p configPush) {
	owner, repo := splitFullName(p.repoFullName)
	log := d.Logger.With("project", proj.Name, "repo", p.repoFullName, "ref", p.sha)
	if owner == "" || repo == "" || p.installationID == 0 {
		log.Warn("config-as-code skipped: missing owner/repo or installation id")
		return
	}
	fetch := func(ctx context.Context, o, r, ref, path string) ([]byte, bool, error) {
		return d.Client.GetFile(ctx, p.installationID, o, r, ref, path)
	}
	reached, superseded := false, false
	err := applyConfigFromRepo(ctx, fetch, func(ctx context.Context, f *spec.File) error {
		newer, err := d.newerConfig(ctx, fetch, owner, repo, p)
		if err != nil {
			return err
		}
		reached = true
		if newer != "" {
			superseded = true
			log.Info("config-as-code skipped: the branch has a newer kuso.yaml", "head", newer)
			d.auditConfigApply(ctx, proj.Name, p.pusher, p.sha, fmt.Sprintf("skipped: %s is at %s now, with a different kuso.yaml", p.branch, newer), "info")
			return nil
		}
		return d.applyPushedConfig(ctx, proj, svcs, p.repoFullName, p.pusher, p.sha, f)
	}, owner, repo, p.sha, proj.Name)
	var other otherProjectError
	switch {
	case superseded:
		return
	case errors.As(err, &other) && hasProject(all, other.file):
		// Two projects may build from one repo; the file is the other's.
		log.Info("config-as-code skipped: kuso.yaml is another project's", "names", other.file)
		return
	case err != nil:
		log.Warn("config-as-code apply", "err", err)
		if !reached {
			d.auditConfigApply(ctx, proj.Name, p.pusher, p.sha, "not applied: "+err.Error(), "warn")
		}
	case !reached:
		return // no kuso.yaml in the repo
	default:
		log.Info("config-as-code applied")
	}
	in := CommitStatusInput{State: CIStateSuccess, Context: configStatusContext, Description: "kuso.yaml applied"}
	if err != nil {
		in.State, in.Description = CIStateFailure, configStatusText(err)
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := d.Client.PostCommitStatus(pctx, p.installationID, owner, repo, p.sha, in); err != nil {
		log.Warn("config-as-code: post commit status", "err", err)
	}
}

// newerConfig returns the head of p's branch when it is another commit with a
// different kuso.yaml, so a push delivered late or again doesn't put an old
// file back over a newer one. The same file is still applied: the newer push
// may be one kuso ignores ([skip ci]). A head that can't be read is an error,
// as for a build: the push may be an old one.
func (d *Dispatcher) newerConfig(ctx context.Context, fetch fetchFunc, owner, repo string, p configPush) (string, error) {
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	head, err := d.Client.ResolveBranchSHA(hctx, p.installationID, owner, repo, p.branch)
	if err == nil && head == "" {
		err = errors.New("GitHub named no commit")
	}
	if err != nil {
		return "", fmt.Errorf("the head of branch %s could not be read, so a newer kuso.yaml can't be ruled out; push again or run `kuso apply`: %w", p.branch, err)
	}
	if head == p.sha {
		return "", nil
	}
	pushed, err := fetchConfig(hctx, fetch, owner, repo, p.sha)
	if err != nil {
		return "", err
	}
	latest, err := fetchConfig(hctx, fetch, owner, repo, head)
	if err != nil {
		return "", err
	}
	if bytes.Equal(pushed, latest) {
		return "", nil
	}
	return head, nil
}

func hasProject(all []kube.KusoProject, name string) bool {
	for i := range all {
		if all[i].Name == name {
			return true
		}
	}
	return false
}

// configStatusText is err for the commit, which more people may read than
// kuso: the file's own faults in full, everything else without what it says
// about the project.
func configStatusText(err error) string {
	var file configFileError
	var steps configStepErrors
	text := "kuso.yaml not applied; the project's audit log says why"
	switch {
	case errors.As(err, &file):
		text = "kuso.yaml not applied: " + err.Error()
	case errors.Is(err, ErrConfigRepoNotBound):
		text = "kuso.yaml not applied: it names a repo the project doesn't use yet; see its audit log"
	case errors.Is(err, ErrConfigExecNotAllowed):
		text = "kuso.yaml not applied: a project admin has to run `kuso apply`; the audit log says why"
	case errors.As(err, &steps):
		names := make([]string, len(steps))
		for i, s := range steps {
			names[i] = s.Op + " " + s.Resource
		}
		text = "kuso.yaml partly applied, failed: " + strings.Join(names, ", ")
	}
	text = strings.Join(strings.Fields(text), " ")
	// GitHub refuses a description over 140 characters.
	if r := []rune(text); len(r) > 140 {
		text = string(r[:139]) + "…"
	}
	return text
}
