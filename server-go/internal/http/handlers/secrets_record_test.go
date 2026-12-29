package handlers

import (
	"context"
	"testing"
)

func TestSecretsRecordedOnlyServiceWide(t *testing.T) {
	t.Parallel()
	var recorded []string
	h := &SecretsHandler{RecordWrite: func(ctx context.Context, project, service, key, summary string, write func(context.Context) error) error {
		recorded = append(recorded, project+"/"+service+" "+summary)
		return write(ctx)
	}}
	wrote := 0
	write := func(context.Context) error { wrote++; return nil }
	if err := h.recorded(t.Context(), "p", "web", "", "API_KEY", "secret set API_KEY", write); err != nil {
		t.Fatal(err)
	}
	if err := h.recorded(t.Context(), "p", "web", "preview-pr-3", "API_KEY", "secret set API_KEY", write); err != nil {
		t.Fatal(err)
	}
	if wrote != 2 || len(recorded) != 1 || recorded[0] != "p/web secret set API_KEY" {
		t.Fatalf("wrote %d, recorded %v", wrote, recorded)
	}
}
