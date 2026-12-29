package handlers

import (
	"errors"
	"fmt"
	"testing"
)

func TestNotFoundMsg(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("projects: not found")
	if got := notFoundMsg(sentinel, sentinel, "service"); got != "service not found" {
		t.Errorf("bare sentinel: got %q", got)
	}
	wrapped := fmt.Errorf("%w: service p/s", sentinel)
	if got := notFoundMsg(wrapped, sentinel, "service"); got != "projects: not found: service p/s" {
		t.Errorf("wrapped: got %q", got)
	}
	if got := notFoundMsg(sentinel, sentinel, ""); got != "resource not found" {
		t.Errorf("empty kind: got %q", got)
	}
}

func TestKindFromOp(t *testing.T) {
	t.Parallel()
	for op, want := range map[string]string{
		"get service":    "service",
		"delete project": "project",
		"drift":          "drift",
		"":               "resource",
	} {
		if got := kindFromOp(op); got != want {
			t.Errorf("kindFromOp(%q) = %q, want %q", op, got, want)
		}
	}
}
