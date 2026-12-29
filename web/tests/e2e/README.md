# E2E tests

Playwright smoke tests for the kuso dashboard. The full E2E surface against a live cluster is in `docs/AGENT_SMOKE_TEST.md`; these are the cheap pre-commit checks.

## Run locally

One-time setup:

```bash
cd web
pnpm install
pnpm exec playwright install chromium     # ~90 MB browser download, gitignored
```

Run everything the way CI does, against the built export (`KUSO_E2E_CHANNEL=chrome` uses the installed Chrome, so the download above isn't needed):

```bash
pnpm build
(cd ../server-go && go run ./cmd/uipreview -dist ../web/out -upstream http://127.0.0.1:9 -addr 127.0.0.1:3199) &
KUSO_E2E_BASE_URL=http://127.0.0.1:3199 KUSO_E2E_CHANNEL=chrome pnpm exec playwright test
```

About 340 tests, 5 minutes with 4 workers. `pnpm test:e2e:mobile` alone also runs against the dev server, or against a real install with `KUSO_E2E_BASE_URL=https://kuso.example.com`.

## What's covered

- **`mobile-smoke.spec.ts`** — login page renders cleanly at iPhone 13 viewport, no horizontal scroll, form fields are tappable, unauthenticated redirects don't leave a blank screen.

- **`card-hit-test.spec.ts`** (`pnpm test:e2e:desktop`, API mocked) — every control on a project card can be clicked.
- **`every-route.spec.ts`** (`pnpm test:e2e:desktop`, API mocked by `mock-api.ts`) — every page stays under a layout-shift budget at 1440 and 390 px, never scrolls sideways, and says so when its reads fail. Runs against the built export only. Set `KUSO_E2E_AXE` to an `axe.min.js` (axe-core isn't a dependency; `npm pack axe-core` gets one) to also run axe on every route in light and dark; without it those tests skip.
- **`forms.spec.ts`** (`pnpm test:e2e:desktop`, API mocked) — forms keep what was typed: the cron picker, edits during a refetch, and leaving a half-filled form. Runs against the built export only.

That's the floor. Anything authenticated needs a live cluster (or a fake API server) and lives in the live-test plan.

## CI

The `web-e2e` jobs in `.github/workflows/test.yml` run every spec between them with the runner's own Chrome after building the export. The axe tests skip there.
