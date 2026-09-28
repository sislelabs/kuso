package auth

import (
	"context"
	"testing"
)

func TestActorName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		claims *Claims
		want   string
	}{
		{"username wins over opaque id", &Claims{UserID: "0123456789abcdef0123456789abcdef", Username: "sam"}, "sam"},
		{"id when no username", &Claims{UserID: "0123456789abcdef0123456789abcdef"}, "0123456789abcdef0123456789abcdef"},
		{"no claims", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			if c.claims != nil {
				ctx = ContextWithClaims(ctx, c.claims)
			}
			if got := ActorName(ctx); got != c.want {
				t.Errorf("ActorName = %q, want %q", got, c.want)
			}
		})
	}
}
