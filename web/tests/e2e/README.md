# E2E tests

Playwright smoke tests for the kuso dashboard. The full E2E surface against a live cluster is in `docs/AGENT_SMOKE_TEST.md`; these are the cheap pre-commit checks.

## Run locally

One-time setup:

```bash
cd web
pnpm install
pnpm exec playwright install chromium     # ~90 MB browser download, gitignored
```

Run the mobile smoke set against the bundled dev server:

```bash
pnpm test:e2e:mobile
```

Run against an already-running instance (e.g. a real kuso install):

```bash
KUSO_E2E_BASE_URL=https://kuso.example.com pnpm test:e2e:mobile
```

## What's covered

- **`mobile-smoke.spec.ts`** — login page renders cleanly at iPhone 13 viewport, no horizontal scroll, form fields are tappable, unauthenticated redirects don't leave a blank screen.

- **`card-hit-test.spec.ts`** (`pnpm test:e2e:desktop`, API mocked) — every control on a project card can be clicked.
- **`every-route.spec.ts`** (`pnpm test:e2e:desktop`, API mocked by `mock-api.ts`) — every page stays under a layout-shift budget at 1440 and 390 px, never scrolls sideways, and says so when its reads fail. Runs against the built export: `pnpm build`, then `go run ./cmd/uipreview -dist ../web/out -upstream http://127.0.0.1:9 -addr :3199` in `server-go/`, then `KUSO_E2E_BASE_URL=http://localhost:3199 pnpm test:e2e:desktop`. `KUSO_E2E_CHANNEL=chrome` uses the installed Chrome. Set `KUSO_E2E_AXE` to an `axe.min.js` (axe-core isn't a dependency; `npm pack axe-core` gets one) to also run axe on every route in light and dark; without it those tests skip.

That's the floor. Anything authenticated needs a live cluster (or a fake API server) and lives in the live-test plan.

## CI

Not wired yet. To turn this on in GitHub Actions, the runner needs `pnpm exec playwright install --with-deps chromium` plus the same `pnpm test:e2e:mobile`. Browsers are not committed and not part of `pnpm install`.
