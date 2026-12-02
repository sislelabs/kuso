package kusoCli

import "testing"

func TestServiceSetVerifyFlags(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"--guard", "on"}, `{"verify":{"guard":true}}`},
		{[]string{"--guard=off", "--verify-window", "5m"}, `{"verify":{"window":"5m","guard":false}}`},
		{[]string{"--verify-check", "/checkout=200#Add to cart", "--verify-check", "/health"},
			`{"verify":{"checks":[{"path":"/checkout","status":200,"contains":"Add to cart"},{"path":"/health"}]}}`},
		{[]string{"--verify-check", "/#Welcome"}, `{"verify":{"checks":[{"path":"/","contains":"Welcome"}]}}`},
		{[]string{"--verify-checks-clear"}, `{"verify":{"checks":[]}}`},
	} {
		got, err := runSetFields(t, nil, c.argv...)
		if err != nil {
			t.Fatalf("%v: %v", c.argv, err)
		}
		if got != c.want {
			t.Errorf("%v:\n got %s\nwant %s", c.argv, got, c.want)
		}
	}
	for _, bad := range [][]string{
		{"--guard", "maybe"},
		{"--verify-check", "checkout"},
		{"--verify-check", "/x=abc"},
		{"--verify-checks-clear", "--verify-check", "/"},
	} {
		if _, err := runSetFields(t, nil, bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
