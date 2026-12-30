package projects

import (
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// A rename refuses the names create refuses: reserved ones and ones over the
// length cap.
func TestRenameService_KeepsCreatesNameRules(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}))
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 3000}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"new", "settings", "logs", strings.Repeat("a", maxServiceSlug+1)} {
		_, createErr := s.AddService(ctx, "alpha", CreateServiceRequest{Name: name, Runtime: "dockerfile", Port: 3000})
		if !errors.Is(createErr, ErrInvalid) {
			t.Fatalf("create %q: %v, want ErrInvalid", name, createErr)
		}
		_, err := s.RenameService(ctx, "alpha", "web", name)
		if !errors.Is(err, ErrInvalid) || err.Error() != createErr.Error() {
			t.Errorf("rename to %q: %v, want what create says: %v", name, err, createErr)
		}
	}
	if _, err := s.GetService(ctx, "alpha", "web"); err != nil {
		t.Errorf("web after the refused renames: %v", err)
	}
}

func TestProjectNames_ReservedAndRoomForAService(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pulse", "summary", "import", "new", "kuso-x"} {
		if err := CheckReservedProjectName(name); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckReservedProjectName(%q) = %v, want ErrInvalid", name, err)
		}
	}
	longest := "p" + strings.Repeat("a", maxProjectName-1)
	if err := validateProjectName(longest); err != nil {
		t.Fatalf("a %d-character name: %v", len(longest), err)
	}
	if err := validateServiceNames(longest, strings.Repeat("s", minServiceNameRoom)); err != nil {
		t.Errorf("the longest project name leaves no room for a %d-character service: %v", minServiceNameRoom, err)
	}
	if err := validateProjectName(longest + "a"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a %d-character name: %v, want ErrInvalid", len(longest)+1, err)
	}
}
