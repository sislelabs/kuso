package kusoCli

import (
	"strings"
	"testing"
)

func TestSecretSetNamesTheEnvironmentsItReached(t *testing.T) {
	for _, tc := range []struct {
		args        []string
		want, other string
	}{
		{[]string{"secret", "set", "shop", "web", "TOKEN", "v"}, "secret TOKEN set on shop/web [production]\n", "Not changed: staging"},
		{[]string{"secret", "set", "shop", "web", "TOKEN", "v", "--env", "staging"}, "secret TOKEN set on shop/web [staging]\n", ""},
		{[]string{"secret", "unset", "shop", "web", "TOKEN", "--yes"}, "secret TOKEN unset on shop/web [production]\n", "Not changed: staging"},
	} {
		(&copyProject{project: "shop", service: "web"}).serve(t)
		var note string
		var err error
		out := captureStdout(t, func() { note, err = runRoot(t, tc.args...) })
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
		}
		if !strings.Contains(out, tc.want) || !strings.Contains(note, tc.other) || tc.other == "" && note != "" {
			t.Errorf("%v\n%s%s", tc.args, out, note)
		}
	}
}
