import { defineConfig, devices } from "@playwright/test";

// Specs against the static export with the API mocked in the browser, so
// they need no backend. CI runs them (the "web e2e" job); how to run them
// locally is in tests/e2e/README.md. The full E2E surface is validated
// against a live cluster (docs/AGENT_SMOKE_TEST.md).

export default defineConfig({
  testDir: "./tests/e2e",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  workers: process.env.CI ? "100%" : undefined,
  reporter: process.env.CI ? "github" : "list",
  use: {
    baseURL: process.env.KUSO_E2E_BASE_URL || "http://localhost:3000",
    trace: "on-first-retry",
    // Static-export apps are slow on first paint while the JS chunks
    // hydrate; bumping the default action timeout from 5s to 15s
    // keeps mobile-network simulations stable.
    actionTimeout: 15_000,
    navigationTimeout: 30_000,
  },
  projects: [
    {
      name: "mobile-chromium",
      testMatch: /mobile-.*\.spec\.ts/,
      // The iPhone descriptor would pick WebKit.
      use: { ...devices["iPhone 13"], browserName: "chromium", channel: process.env.KUSO_E2E_CHANNEL },
    },
    {
      // KUSO_E2E_CHANNEL=chrome uses the installed Chrome.
      name: "desktop-chromium",
      testMatch: /(card-hit-test|every-route|forms|page-state)\.spec\.ts/,
      use: { ...devices["Desktop Chrome"], channel: process.env.KUSO_E2E_CHANNEL },
    },
  ],
  // Boot the dev server for local runs. CI sets KUSO_E2E_BASE_URL
  // against an already-running instance and skips this.
  webServer: process.env.KUSO_E2E_BASE_URL
    ? undefined
    : {
        command: "npm run dev",
        url: "http://localhost:3000",
        reuseExistingServer: !process.env.CI,
        timeout: 120_000,
      },
});
