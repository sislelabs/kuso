import { expect, test, type Page } from "@playwright/test";
import { mockApi } from "./mock-api";

// What a page does with a failed read or a half-finished edit. Runs like
// every-route.spec.ts: against the built export, API mocked.
test.skip(!process.env.KUSO_E2E_BASE_URL, "needs the built export, see every-route.spec.ts");

test.describe("a link into a project that can't be read", () => {
  for (const status of [404, 403]) {
    for (const path of ["services/web", "services/gone-web", "services/web?env=staging", "addons/db", "addons/gone-db", "settings", ""]) {
      test(`${status} /projects/gone/${path} settles on an error`, async ({ page }) => {
        await mockApi(page);
        let calls = 0;
        await page.route(/\/api\/projects\/gone/, (route) => {
          calls++;
          return route.fulfill({ status, json: { error: "project not found" } });
        });
        await page.goto(`/projects/gone/${path}`);
        await expect(page.getByText(/not found|don.t have access|couldn.t (load|find)/i).first()).toBeVisible();
        await page.waitForTimeout(1500);
        const settled = calls;
        await page.waitForTimeout(2000);
        expect(calls, "still asking").toBe(settled);
        expect(settled).toBeLessThan(20);
      });
    }
  }
});

test("a failed session re-check keeps the page and what is typed in it", async ({ page }) => {
  await page.clock.install();
  await mockApi(page);
  await page.goto("/projects/shop/settings");
  await page.getByLabel("Description").first().fill("half a sentence");
  let checks = 0;
  await page.route("**/api/users/profile", (route) => {
    checks++;
    return route.fulfill({ status: 503, json: { error: "control-plane database unavailable", code: "db_unavailable" } });
  });
  await page.clock.fastForward(61_000);
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  for (let i = 0; i < 6; i++) {
    await page.clock.fastForward(5_000);
    await page.waitForTimeout(100);
  }
  expect(checks).toBeGreaterThanOrEqual(3);
  await expect(page.getByLabel("Description").first()).toHaveValue("half a sentence");
});

test.describe("unsaved settings", () => {
  const description = (page: Page) => page.getByLabel("Description").first();
  const dialog = (page: Page) => page.getByRole("alertdialog");
  const open = async (page: Page) => {
    await mockApi(page);
    await page.goto("/projects");
    await page.locator('a[href="/projects/shop"]').first().click();
    await page.waitForURL("**/projects/shop");
    await page.locator('a[href="/projects/shop/settings"]').first().click();
    await expect(description(page)).toBeVisible();
  };

  test("ask before a link and before Back, and go once discarded", async ({ page }) => {
    await open(page);
    await description(page).fill("typed");
    await page.locator('header a[href="/projects"]').first().click();
    await expect(dialog(page)).toContainText("Project settings");
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await expect(description(page)).toHaveValue("typed");

    await page.evaluate(() => window.history.back());
    await expect(dialog(page)).toBeVisible();
    await expect(page).toHaveURL(/\/projects\/shop\/settings$/);
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await expect(description(page)).toHaveValue("typed");

    await page.evaluate(() => window.history.back());
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await page.waitForURL("**/projects/shop");
    await expect(description(page)).toHaveCount(0);
    await page.goForward();
    await expect(description(page)).not.toHaveValue("typed");
  });

  test("ask before a reload, only while dirty", async ({ page }) => {
    const asked: string[] = [];
    page.on("dialog", (d) => {
      asked.push(d.type());
      void d.accept();
    });
    await open(page);
    await page.reload();
    expect(asked).toEqual([]);
    await description(page).fill("typed");
    await page.reload();
    expect(asked).toEqual(["beforeunload"]);
  });

  test("don't ask on an untouched form or after a save", async ({ page }) => {
    await open(page);
    await page.locator('header a[href="/projects"]').first().click();
    await page.waitForURL("**/projects");
    await page.goBack();
    await description(page).fill("typed");
    await page.getByRole("button", { name: /^Save/ }).first().click();
    await expect(page.getByText("General saved")).toBeVisible();
    await page.locator('header a[href="/projects"]').first().click();
    await page.waitForURL("**/projects");
    await expect(dialog(page)).toHaveCount(0);
  });

  for (const [path, field] of [
    ["/settings/config", "ClusterIssuer"],
    ["/settings/builds", "Memory limit"],
    ["/settings/profile", "First name"],
    ["/settings/usage", "Per vCPU a month"],
    ["/settings/backups", "Bucket"],
    ["/projects/shop/addons/db?tab=settings", "Storage"],
  ]) {
    test(`${path} asks only once edited`, async ({ page }) => {
      await mockApi(page);
      const home = page.locator('header a[href="/projects"]').first();
      await page.goto(path);
      const input = page.getByRole("main").getByLabel(field).first();
      await expect(input).toBeVisible();
      await page.waitForLoadState("networkidle");
      await home.click();
      await page.waitForURL("**/projects");
      await page.goBack();
      await expect(input).toBeVisible();
      await page.waitForLoadState("networkidle");
      await input.fill("70");
      await home.click();
      await dialog(page).getByRole("button", { name: "Discard" }).click();
      await page.waitForURL("**/projects");
      await expect(dialog(page)).toHaveCount(0);
    });
  }

  test("switching addon from the rail asks once", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop/addons/db?tab=settings");
    await page.getByLabel("Storage").first().fill("70Gi");
    await page.locator('a[href="/projects/shop/addons/cache"]').first().click();
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await page.waitForURL("**/projects/shop/addons/cache");
    await page.waitForTimeout(500);
    await expect(dialog(page)).toHaveCount(0);
  });

  test("come back after signing in again", async ({ page }) => {
    await open(page);
    await description(page).fill("typed");
    await page.route("**/api/projects/shop", (route) =>
      route.request().method() === "GET" ? route.fallback() : route.fulfill({ status: 401, json: { error: "unauthorized" } }),
    );
    await page.getByRole("button", { name: /^Save/ }).first().click();
    await page.waitForURL("**/login?next=**");
    await page.goto("/projects/shop/settings");
    await expect(description(page)).toHaveValue("typed");
  });
});

test("the review shows a variable's current value and deploys only against it", async ({ page }) => {
  await mockApi(page);
  let live = "teammate";
  const sent: { envSeen?: unknown }[] = [];
  await page.route(/\/api\/projects\/shop\/services\/web\/env(\?|$)/, (route) =>
    route.fulfill({ json: { envVars: [{ name: "LOG_LEVEL", value: live }] } }),
  );
  await page.route("**/api/projects/shop/services/web/changes", (route) => {
    sent.push(route.request().postDataJSON());
    live = "third";
    return route.fulfill({ status: 409, json: { error: "LOG_LEVEL changed since you reviewed it, so nothing was applied.", code: "env_changed" } });
  });
  await page.addInitScript(() =>
    sessionStorage.setItem(
      "kuso.staged.v1",
      JSON.stringify({ shop: { web: { env: { set: [{ name: "LOG_LEVEL", value: "debug", before: "info", sensitive: false }], unset: [] } } } }),
    ),
  );
  await page.goto("/projects/shop");
  await page.getByRole("button", { name: "Review and deploy" }).click();
  const review = page.getByRole("dialog").filter({ hasText: "Review staged changes" });
  await expect(review).toContainText("Someone changed LOG_LEVEL since you staged it");
  await expect(review).toContainText("teammate");
  await review.getByRole("button", { name: "Deploy changes" }).click();
  await expect(review).toContainText("nothing was applied");
  await expect(review).toContainText("third");
  expect(sent).toHaveLength(1);
  expect(sent[0]!.envSeen).toEqual({ LOG_LEVEL: { name: "LOG_LEVEL", value: "teammate" } });
});

test.describe("a new project whose service isn't created", () => {
  const submit = async (page: Page, open: (page: Page) => Promise<void>) => {
    await mockApi(page);
    const projects: unknown[] = [];
    const services: { name: string; body: { envValues?: unknown; port?: number } }[] = [];
    await page.route("**/api/projects", (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      projects.push(route.request().postDataJSON());
      return route.fulfill({ status: 201, json: { metadata: { name: "x" } } });
    });
    await page.route(/\/api\/projects\/[^/]+\/services$/, (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      services.push({ name: new URL(route.request().url()).pathname, body: route.request().postDataJSON() });
      return services.length === 1
        ? route.fulfill({ status: 500, json: { error: "internal" } })
        : route.fulfill({ status: 201, json: { metadata: { name: "x" }, firstBuild: { triggered: true } } });
    });
    await page.goto("/projects/new");
    await open(page);
    await page.getByRole("button", { name: "Create & deploy" }).click();
    await expect(page.getByRole("main").getByRole("alert")).toContainText("was created, but its service wasn't");
    await expect(page).toHaveURL(/\/projects\/new$/);
    await page.getByRole("button", { name: "Try the service again" }).click();
    await page.waitForURL(/\/services\//);
    expect(projects).toHaveLength(1);
    expect(services).toHaveLength(2);
    expect(services[1]).toEqual(services[0]);
    expect(services[1]!.body.envValues).toEqual([{ name: "STRIPE_KEY", value: "k" }]);
    expect(services[1]!.body.port).toBe(4321);
  };

  test("from a repository keeps the .env and build settings", async ({ page }) => {
    await submit(page, async () => {
      await page.getByText("acme/shop").first().click();
      await page.getByRole("button", { name: /Build settings/ }).click();
      await page.locator("#import-port").fill("4321");
      await page.getByRole("button", { name: /Environment variables/ }).click();
      await page.locator("#import-env").fill("STRIPE_KEY=k");
    });
  });

  test("from an image keeps the .env and port", async ({ page }) => {
    await submit(page, async () => {
      await page.getByRole("radio", { name: /container image/i }).click();
      await page.locator("#image-ref").fill("ghcr.io/acme/api:1.4");
      await page.locator("#image-port").fill("4321");
      await page.locator("#image-env").fill("STRIPE_KEY=k");
    });
  });
});

test("a long vulnerability list draws 100 rows, filters over all of them and opens in full", async ({ page }) => {
  await mockApi(page);
  await page.route(/\/api\/projects\/shop\/services\/api\/vulns(\?|$)/, async (route) => {
    const findings = Array.from({ length: 558 }, (_, i) => ({
      vulnId: `CVE-2026-${1000 + i}`, pkgName: i === 500 ? "leftpad" : "openssl", pkgType: "debian", installedVersion: "1", severity: "LOW", ignored: false,
    }));
    const scan = { id: 1, digest: "d", imageRef: "i", status: "succeeded", reason: "nightly", createdAt: new Date().toISOString(), counts: { critical: 0, high: 0, medium: 0, low: 558, unknown: 0, fixableCritical: 0, fixableHigh: 0 }, ignoredCount: 0 };
    return route.fulfill({ json: { policy: "inherit", effectiveMode: "report", image: { ownerKind: "service", project: "shop", service: "api", env: "production", imageRef: "i", digest: "d", scan }, findings } });
  });
  await page.goto("/projects/shop/services/api?tab=vulnerabilities");
  const table = page.getByRole("table", { name: "Vulnerabilities" });
  const rows = table.locator("tbody tr");
  await expect(rows).toHaveCount(100);
  await page.getByRole("searchbox", { name: "Filter findings" }).fill("leftpad");
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText("CVE-2026-1500");
  await page.getByRole("searchbox", { name: "Filter findings" }).fill("");
  await page.getByRole("button", { name: "Show all 558" }).press("Enter");
  await expect(rows).toHaveCount(558);
  await expect(rows.nth(100)).toBeFocused();
});
