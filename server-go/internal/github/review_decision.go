package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// reviewForge returns the host a reviewer's decision can be posted to, nil
// when there is none: long after the PR's last event, only GitHub is
// reachable without that event (through the App).
func (d *Dispatcher) reviewForge(proj *kube.KusoProject, repoID string, number int) *githubForge {
	repo, ok := strings.CutPrefix(repoID, "github.com/")
	if !ok || proj == nil || proj.Spec.GitHub == nil {
		return nil
	}
	f := &githubForge{c: d.Client, installationID: proj.Spec.GitHub.InstallationID, repo: repo, number: number}
	if !f.usable() {
		return nil
	}
	return f
}

// reviewRetryDelays are the waits between tries to post a decision on a PR
// whose host doesn't answer.
var reviewRetryDelays = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute}

// AnnounceReviewDecision posts a reviewer's decision on the pull request and
// sends a notification, in the background: the decision is stored already,
// and an unreachable git host must not fail it. Decisions of one PR go out in
// order.
func (d *Dispatcher) AnnounceReviewDecision(rev db.PreviewReview) {
	d.serial.submit("review:"+rev.ID, func() { d.announceReviewDecision(rev, reviewRetryDelays) })
}

func (d *Dispatcher) announceReviewDecision(rev db.PreviewReview, retries []time.Duration) {
	ctx := d.BaseCtxOrTODO()
	err := d.postReviewDecision(ctx, rev)
	d.notifyReviewDecision(rev, err)
	for _, wait := range retries {
		if err == nil || errors.Is(err, errNoForge) {
			break
		}
		time.Sleep(wait)
		err = d.postReviewDecision(ctx, rev)
	}
	if err != nil {
		d.Logger.Warn("reviewer decision not posted on the PR", "project", rev.Project, "repo", rev.Repo, "pr", rev.PRNumber, "err", err)
	}
}

func (d *Dispatcher) postReviewDecision(ctx context.Context, rev db.PreviewReview) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if d.DB != nil {
		// Decided again since: that decision is posted by its own call,
		// perhaps on another replica, and this one must not land on top.
		now, err := d.DB.GetPreviewReviewByToken(ctx, rev.Token)
		if err != nil {
			return fmt.Errorf("read the review: %w", err)
		}
		if now.Decision != rev.Decision || now.DecisionComment != rev.DecisionComment || now.DecidedBy != rev.DecidedBy {
			return nil
		}
	}
	proj, err := d.Kube.GetKusoProject(ctx, d.Namespace, rev.Project)
	if err != nil {
		return fmt.Errorf("get project %s: %w", rev.Project, err)
	}
	f := d.reviewForge(proj, rev.Repo, rev.PRNumber)
	if f == nil {
		return errNoForge
	}
	owner, name, _ := strings.Cut(f.repo, "/")
	// One comment, edited: whoever holds the link can decide again and again.
	marker := "<!-- kuso:review-decision " + rev.ID + " -->"
	return f.c.UpsertPRComment(ctx, f.installationID, owner, name, f.number, marker, marker+"\n"+reviewDecisionComment(rev))
}

func reviewDecisionTitle(decision string) string {
	switch decision {
	case "approved":
		return "Preview approved"
	case "changes_requested":
		return "Changes requested on the preview"
	}
	return "Preview denied"
}

// reviewDecisionComment is the decision in Markdown. The name and the text
// come from whoever holds the link, so both are shown as code: no mentions,
// images, links or HTML comments (kuso finds its own comments by those).
func reviewDecisionComment(rev db.PreviewReview) string {
	name := strings.Join(strings.Fields(strings.ReplaceAll(rev.DecidedBy, "`", "'")), " ")
	out := fmt.Sprintf("**%s** by `%s` (the name given on the review page)", reviewDecisionTitle(rev.Decision), defuseHTMLComment(name))
	if text := strings.TrimSpace(rev.DecisionComment); text != "" {
		fence := "```"
		for strings.Contains(text, fence) {
			fence += "`"
		}
		out += "\n\n" + fence + "text\n" + defuseHTMLComment(text) + "\n" + fence
	}
	return out
}

// chatDefuser takes the meaning out of what chat channels read as markup in
// an outsider's text: mentions (<!channel>, @all) and links with another text.
// No "*": a renderer that strips "**" would join what it kept apart.
var chatDefuser = strings.NewReplacer("<", "‹", ">", "›", "@", "@\u200b", "[", "［", "]", "］", "`", "'", "*", "")

func defuseHTMLComment(s string) string { return strings.ReplaceAll(s, "<!--", "<! --") }

func (d *Dispatcher) notifyReviewDecision(rev db.PreviewReview, postErr error) {
	if d.Notifier == nil {
		return
	}
	t := previewTarget{pr: rev.PRNumber}
	if strings.HasPrefix(rev.Repo, "github.com/") {
		t.url = fmt.Sprintf("https://%s/pull/%d", rev.Repo, rev.PRNumber)
	}
	text := []rune(strings.TrimSpace(rev.DecisionComment))
	if len(text) > 500 {
		text = append(text[:499], '…')
	}
	body := chatDefuser.Replace(strings.TrimSpace(fmt.Sprintf("%s, by %s.\n%s", rev.PRTitle, rev.DecidedBy, string(text))))
	switch {
	case errors.Is(postErr, errNoForge):
		body += "\nkuso can't post it on the pull request."
	case postErr != nil:
		body += "\nIt is not on the pull request yet: the git host didn't take it. kuso tries again for a few minutes."
	}
	link, links := t.cardLinks(rev.Project, "")
	d.Notifier.Emit(builds.EventEnvelope{
		URL:      link,
		Links:    links,
		Type:     string(notify.EventPreviewReviewed),
		Title:    fmt.Sprintf("%s: %s PR #%d", reviewDecisionTitle(rev.Decision), rev.Project, rev.PRNumber),
		Body:     body,
		Project:  rev.Project,
		Env:      t.scope(),
		Severity: "info",
	})
}
