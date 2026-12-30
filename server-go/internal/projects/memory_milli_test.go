package projects

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateNewResources_MilliMemory(t *testing.T) {
	t.Parallel()
	stored := map[string]any{"limits": map[string]any{"memory": "512m"}}
	if err := validateNewResources(nil, stored, nil, nil); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "did you mean 512Mi?") {
		t.Errorf("new 512m: got %v, want ErrInvalid suggesting 512Mi", err)
	}
	if err := validateNewResources(stored, stored, nil, nil); err != nil {
		t.Errorf("a patch that leaves a stored 512m alone was refused: %v", err)
	}
}
