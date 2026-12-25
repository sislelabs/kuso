package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"kuso/server/internal/addonop"
)

const hostChange addonop.Op = "domain change"

type hostsLockedKey struct{}

// lockHosts keeps the check that a host is free and the write that takes it
// together, on every replica: two projects adding one host at the same moment
// both found it free. A wildcard covers one label, so all hosts that can
// overlap have the same parent domain, and that is what is locked. Take it
// before the service lock.
func (s *Service) lockHosts(ctx context.Context, hosts ...string) (context.Context, func(), error) {
	var parents []string
	for _, h := range hosts {
		_, parent, ok := strings.Cut(strings.ToLower(strings.TrimSpace(h)), ".")
		if !ok {
			parent = h
		}
		parents = append(parents, parent)
	}
	slices.Sort(parents)
	var unlocks []func()
	unlock := func() {
		for _, u := range slices.Backward(unlocks) {
			u()
		}
	}
	for _, parent := range slices.Compact(parents) {
		sum := sha256.Sum256([]byte(parent))
		held, done, err := s.lockEnv(ctx, s.Namespace, "host-"+hex.EncodeToString(sum[:8]), hostChange)
		if err != nil {
			unlock()
			if errors.Is(err, addonop.ErrBusy) {
				return ctx, nil, fmt.Errorf("%w: another domain under %s is being changed; try again", ErrConflict, parent)
			}
			return ctx, nil, err
		}
		ctx, unlocks = held, append(unlocks, done)
	}
	return context.WithValue(ctx, hostsLockedKey{}, true), unlock, nil
}

// hostsLocked: the caller holds lockHosts, so what a check reads must include
// what the holder before it wrote, which the informer may not have yet.
func hostsLocked(ctx context.Context) bool { return ctx.Value(hostsLockedKey{}) != nil }
