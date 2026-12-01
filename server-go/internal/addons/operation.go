package addons

import (
	"context"
	"errors"
	"fmt"
	"time"

	"kuso/server/internal/addonop"
)

// beginOp keeps op apart from everything else done to the addon
// (internal/addonop). The context is the one to go on with.
func (s *Service) beginOp(ctx context.Context, ns, fqn string, op addonop.Op, ttl time.Duration) (context.Context, func(), error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return ctx, func() {}, nil
	}
	l, err := addonop.For(s.Kube).Begin(ctx, ns, fqn, op, ttl)
	if err != nil {
		return ctx, nil, opConflict(err)
	}
	return l.Holding(ctx), func() { l.Release(ctx) }, nil
}

func opConflict(err error) error {
	if errors.Is(err, addonop.ErrBusy) {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}
