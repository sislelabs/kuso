package kusoCli

import "testing"

func TestCompactValueShowsAClearAsUnset(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{nil, "(unset)"},
		{map[string]any{"clear": true}, "(unset)"},
		{map[string]any{"command": []any{"api", "migrate"}}, `{"command":["api","migrate"]}`},
		{map[string]any{"clear": false}, `{"clear":false}`},
	} {
		if got := compactValue(c.v); got != c.want {
			t.Errorf("compactValue(%v) = %s, want %s", c.v, got, c.want)
		}
	}
}
