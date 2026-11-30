package handlers

import (
	"context"
	"time"

	"github.com/gorilla/websocket"

	"kuso/server/internal/auth"
)

// wsPermFailures is how many permission re-checks in a row must fail
// before an open socket is closed. The resolver answers "no permissions"
// when Postgres is unreachable, and a blip must not end every shell.
const wsPermFailures = 3

// watchWSAccess re-runs a socket's authorization on the keepalive tick and
// closes it (calling cancel) once the token is revoked or allowed says no.
// allowed gets a context carrying freshly resolved claims.
func watchWSAccess(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, issuer *auth.Issuer, claims *auth.Claims, allowed func(context.Context, *auth.Claims) bool) {
	t := time.NewTicker(wsPingInterval)
	go func() {
		defer t.Stop()
		denied := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			cctx, done := context.WithTimeout(ctx, 5*time.Second)
			c := *claims
			revoked := issuer.CheckRevoked(cctx, &c)
			if !revoked {
				issuer.ResolvePermissions(cctx, &c)
				if allowed(auth.ContextWithClaims(cctx, &c), &c) {
					denied = 0
				} else {
					denied++
				}
			}
			done()
			if ctx.Err() != nil {
				return
			}
			if revoked || denied >= wsPermFailures {
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "access revoked"),
					time.Now().Add(wsWriteTimeout))
				cancel()
				_ = conn.Close()
				return
			}
		}
	}()
}
