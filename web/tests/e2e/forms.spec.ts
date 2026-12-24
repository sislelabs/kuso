import { expect, test, type Page } from "@playwright/test";
import { mockApi, mockReply } from "./mock-api";

// Forms keep what was typed. Runs like every-route.spec.ts: against the
// built export, API mocked.
test.skip(!process.env.KUSO_E2E_BASE_URL, "needs the built export, see every-route.spec.ts");

const home = (page: Page) => page.locator('header a[href="/projects"]').first();
const CRONS = "/projects/shop/services/api?tab=crons";
const BACKUPS = "/projects/shop/addons/db?tab=backups";

test.describe("the cron picker", () => {
  const openNew = async (page: Page) => {
    await mockApi(page);
    await page.goto(CRONS);
    await page.getByRole("button", { name: "Add cron" }).click();
    await page.getByLabel("Name").first().fill("report");
    await page.getByLabel("Command").fill("node report.js");
  };
  const created = (page: Page) => page.waitForRequest((r) => r.method() === "POST" && r.url().endsWith("/crons")).then((r) => (r.postDataJSON() as { schedule: string }).schedule);

  for (const how of ["typed", "pasted"] as const) {
    test(`saves a ${how} expression exactly, though its start reads as a preset`, async ({ page }) => {
      await openNew(page);
      await page.getByRole("button", { name: "Custom" }).click();
      const input = page.getByLabel("Cron expression");
      await expect(input).toHaveValue("0 3 * * *");
      await input.press("ControlOrMeta+a");
      if (how === "typed") await input.pressSequentially("0 3 * * 1-5");
      else await input.fill("0 3 * * 1");
      const want = how === "typed" ? "0 3 * * 1-5" : "0 3 * * 1";
      await expect(input).toHaveValue(want);
      const sent = created(page);
      await page.getByRole("button", { name: "Create cron" }).click();
      expect(await sent).toBe(want);
    });
  }

  test("lets the hour be cleared and typed again", async ({ page }) => {
    await openNew(page);
    const hour = page.getByLabel("Hour (UTC)");
    await hour.press("End");
    await hour.press("Backspace");
    await expect(hour).toHaveValue("");
    await hour.pressSequentially("9");
    await expect(page.getByText("cron: 0 9 * * *")).toBeVisible();
    await hour.fill("");
    await hour.blur();
    await expect(hour).toHaveValue("9");
  });

  test("clearing the backup expression doesn't turn backups off, and Discard restores it", async ({ page }) => {
    await mockApi(page);
    await page.goto(BACKUPS);
    await page.getByRole("button", { name: "Custom" }).click();
    const input = page.getByLabel("Cron expression");
    await input.fill("");
    await expect(input).toHaveValue("");
    await expect(page.getByRole("switch", { name: /Back up to S3/ })).toBeChecked();
    await input.fill("5 1 * * 1-5");
    await page.getByRole("button", { name: "Discard" }).click();
    await expect(page.getByText("cron: 0 3 * * *")).toBeVisible();
    await expect(page.getByLabel("Hour (UTC)")).toHaveValue("3");
  });
});

test("a cron that changes while it is edited keeps the typed command", async ({ page }) => {
  await page.clock.install();
  await mockApi(page);
  const [cron] = mockReply("/api/projects/shop/crons") as { spec: object; status: object }[];
  let changed = false;
  await page.route(/\/api\/projects\/shop\/(services\/api\/)?crons$/, (route) =>
    route.fulfill({ json: [changed ? { ...cron, spec: { ...cron.spec, displayName: "renamed" } } : cron] }),
  );
  await page.goto(CRONS);
  await page.getByRole("button", { name: /^Edit/ }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("Command").fill("node mine.js");
  changed = true;
  await page.clock.fastForward(60_000);
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await expect(dialog.getByLabel("Label")).toHaveValue("renamed");
  await expect(dialog.getByLabel("Command")).toHaveValue("node mine.js");
});

test("a cluster config field leaves raw edits alone, and waits for valid JSON", async ({ page }) => {
  await mockApi(page);
  await page.goto("/settings/config");
  await page.getByRole("button", { name: "Show" }).click();
  const raw = page.getByLabel("Spec JSON");
  await raw.fill('{"myKey":1');
  await expect(page.getByLabel("ClusterIssuer")).toBeDisabled();
  await raw.fill('{"myKey":1}');
  await page.getByLabel("ClusterIssuer").fill("mine");
  expect(JSON.parse(await raw.inputValue())).toEqual({ myKey: 1, clusterissuer: "mine" });
});

test("the welcome tip uses the project's base domain", async ({ page }) => {
  await mockApi(page);
  await page.goto("/welcome?step=3&project=shop");
  await expect(page.getByText("web.shop.example.com")).toBeVisible();
});

test("Insights without Prometheus says so and still renders", async ({ page }) => {
  await mockApi(page);
  const insights = mockReply("/api/insights") as { services: object[] };
  await page.route("**/api/insights?*", (route) =>
    route.fulfill({ json: { ...insights, requestsAvailable: false, services: insights.services.map((s) => ({ ...s, requests: null, p95: null, errorRate: null })) } }),
  );
  await page.goto("/insights");
  await expect(page.getByText(/Prometheus isn.t answering/).first()).toBeVisible();
  await expect(page.getByRole("heading", { name: "Recent changes" })).toBeVisible();
});

test.describe("a half-filled form asks before the page is left", () => {
  const cases: [string, string, (page: Page) => Promise<void>][] = [
    ["Backup schedule", BACKUPS, (p) => p.getByRole("switch", { name: /Back up to S3/ }).click()],
    [
      "Node labels",
      "/settings/nodes",
      async (p) => {
        await p.getByRole("button", { name: "Add", exact: true }).first().click();
        await p.getByLabel("Label key").fill("gpu");
      },
    ],
    [
      "New cron",
      CRONS,
      async (p) => {
        await p.getByRole("button", { name: "Add cron" }).click();
        await p.getByLabel("Command").fill("node x.js");
      },
    ],
    ["One-off run", "/projects/shop/services/api?tab=runs", (p) => p.getByLabel("Command").first().fill("node x.js")],
    ["New token", "/settings/tokens", (p) => p.getByLabel("Name").first().fill("laptop")],
    ["Compose import", "/settings/import-compose", (p) => p.getByLabel("docker-compose.yml").fill("services: {}")],
    [
      "Maintenance mode",
      "/projects/shop/services/api?tab=settings",
      async (p) => {
        await p.getByRole("button", { name: /Advanced settings/ }).click();
        await p.getByPlaceholder("Back at 14:00 UTC").fill("soon");
      },
    ],
  ];
  for (const [label, path, edit] of cases) {
    test(label, async ({ page }) => {
      await mockApi(page);
      await page.route(/\/services\/api\/envs?\/production\/access$|\/services\/api\/access/, (route) =>
        route.fulfill({ json: { password: { enabled: false }, maintenance: { enabled: false }, ipAllowList: { ranges: [] } } }),
      );
      await page.goto(path);
      await edit(page);
      await home(page).click();
      const dialog = page.getByRole("alertdialog");
      await expect(dialog).toContainText(label === "Backup schedule" ? "Addon settings" : label);
      await dialog.getByRole("button", { name: "Discard" }).click();
      await page.waitForURL("**/projects");
      await expect(dialog).toHaveCount(0);
    });
  }
});
