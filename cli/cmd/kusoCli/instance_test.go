package kusoCli

import (
	"slices"
	"testing"
)

func TestSavedInstances(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	orig := saved
	t.Cleanup(func() { saved = orig })

	saved = savedInstances{}
	saved.put("stage", "https://stage.example")
	saved.put("prod", "https://old.example")
	saved.put("prod", "https://prod.example")
	if err := saveInstances(); err != nil {
		t.Fatal(err)
	}
	loadInstances()
	if got := saved.names(); !slices.Equal(got, []string{"prod", "stage"}) {
		t.Errorf("names = %v", got)
	}
	if got := saved.current(); got.Name != "prod" || got.ApiUrl != "https://prod.example" || got.IacBaseDir != ".kuso" {
		t.Errorf("current = %+v", got)
	}

	saved.remove("stage")
	if saved.selected != "prod" {
		t.Error("removing another instance changed the selected one")
	}
	saved.remove("prod")
	if saved.current() != (Instance{}) || len(saved.names()) != 0 {
		t.Errorf("after removing all: %+v", saved)
	}
}
