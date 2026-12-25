package cronwatch

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// The error is logged, and a Slack or Discord webhook URL is the secret.
func TestDispatchWebhook_ErrorDoesNotQuoteTheURL(t *testing.T) {
	w := &Watcher{Logger: slog.Default(), HTTP: allowLoopbackWebhook(t)}
	cron := &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "kuso"},
		Spec:       kube.KusoCronSpec{Project: "alpha", OnFailure: &kube.KusoCronOnFailure{WebhookURL: "http://127.0.0.1:1/hook/s3cr3t"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := w.dispatchWebhook(ctx, cron, failedJob("j", "c", "u"))
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("err = %v", err)
	}
	if err := validateWebhookURL("http://host/s3cr3t%zz"); err == nil || strings.Contains(err.Error(), "/s3cr3t") {
		t.Errorf("err = %v", err)
	}
}
