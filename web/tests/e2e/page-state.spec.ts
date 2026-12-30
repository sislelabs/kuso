import { expect, test, type Page } from "@playwright/test";
import { mockApi, mockReply } from "./mock-api";

// What a page does with a failed read or a half-finished edit. Runs like
// every-route.spec.ts: against the built export, API mocked.
test.skip(!process.env.KUSO_E2E_BASE_URL, "needs the built export, see every-route.spec.ts");

test.describe("a link into a project that can't be read", () => {
  for (const status of [404, 403]) {
    for (const path of ["services/web", "services/gone-web", "services/web?env=staging", "services/new", "addons/db", "addons/gone-db", "settings", ""]) {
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
    ["/settings/builds", "Memory limit"],
    ["/settings/profile", "First name"],
    ["/settings/usage", "Per vCPU a month"],
    ["/settings/backups", "Bucket"],
    ["/settings/incident-agent", "Agent image"],
    ["/settings/sessions", "Days"],
    ["/settings/drains", "Name"],
    ["/settings/instance-secrets", "Key"],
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

  // The page adds ?tab= to its own URL a moment after it opens.
  const CACHE_PAGE = /\/projects\/shop\/addons\/cache(\?|$)/;

  test("switching addon from the rail asks once", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop/addons/db?tab=settings");
    await page.getByLabel("Storage").first().fill("70Gi");
    await page.locator('a[href="/projects/shop/addons/cache"]').first().click();
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await page.waitForURL(CACHE_PAGE);
    await page.waitForTimeout(500);
    await expect(dialog(page)).toHaveCount(0);
  });

  test("switching resource below desktop width asks", async ({ page }) => {
    await page.setViewportSize({ width: 800, height: 900 });
    await mockApi(page);
    await page.goto("/projects/shop/addons/db?tab=settings");
    await page.getByLabel("Storage").first().fill("70Gi");
    const to = async (name: string) => {
      await page.getByRole("button", { name: /Switch resource/ }).click();
      await page.getByRole("option", { name }).click();
    };
    await to("cache");
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await expect(page.getByLabel("Storage").first()).toHaveValue("70Gi");
    await to("cache");
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await page.waitForURL(CACHE_PAGE);
  });

  test("a .env line that can't be staged asks before leaving the service", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop/services/api?tab=variables");
    await page.getByRole("radio", { name: "Raw .env" }).click();
    await page.getByRole("textbox", { name: "Variables as .env" }).pressSequentially("not a variable\n");
    await page.locator('header a[href="/projects"]').first().click();
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await page.waitForURL("**/projects");
  });

  test("a notification channel asks before leaving, closing and switching, and survives a refetch", async ({ page }) => {
    await mockApi(page);
    let enabled = true;
    const channel = (i: number) => ({ id: `n${i}`, name: `chan-${i}`, type: "discord", enabled: i ? true : enabled, pipelines: [], events: [], config: { url: "https://example.com/hook" } });
    await page.route("**/api/notifications", (route) => route.fulfill({ json: [channel(0), channel(1)] }));
    await page.route("**/api/notifications/n0", (route) => {
      enabled = false;
      return route.fulfill({ json: {} });
    });
    await page.goto("/settings/notifications");
    const main = page.getByRole("main");
    const name = main.getByPlaceholder("e.g. team-discord");
    await main.getByRole("button", { name: "Edit" }).first().click();
    await main.getByRole("button", { name: "Close" }).click();
    await expect(dialog(page)).toHaveCount(0);
    await main.getByRole("button", { name: "Edit" }).first().click();
    await name.fill("typed");
    await main.getByRole("switch", { name: "Disable chan-0" }).click();
    await expect(main.getByRole("switch", { name: "Enable chan-0" })).toBeVisible();
    await expect(name).toHaveValue("typed");
    for (const leave of [
      main.getByRole("button", { name: "Close" }),
      main.getByRole("button", { name: "Edit" }),
      main.getByRole("button", { name: "New channel" }),
      page.locator('header a[href="/projects"]').first(),
    ]) {
      await leave.click();
      await dialog(page).getByRole("button", { name: "Keep editing" }).click();
      await expect(name).toHaveValue("typed");
    }
    await main.getByRole("button", { name: "Edit" }).click();
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await expect(name).toHaveValue("chan-1");
  });

  for (const view of ["canvas", "list"]) {
    test(`Back then Keep editing leaves the addon panel as it was (${view})`, async ({ page }) => {
      await mockApi(page);
      await page.goto(`/projects/shop?view=${view}`);
      await page.getByText("Postgres").locator("visible=true").first().click();
      await page.getByRole("tab", { name: "Settings" }).click();
      const storage = page.getByLabel("Storage").first();
      await storage.fill("70Gi");
      for (let i = 0; i < 2; i++) {
        await page.goBack();
        await dialog(page).getByRole("button", { name: "Keep editing" }).click();
        await expect(dialog(page)).toHaveCount(0);
        await page.waitForTimeout(500);
        await expect(page.getByRole("tab", { name: "Settings", selected: true })).toBeVisible();
        await expect(storage).toHaveValue("70Gi");
        await expect(page).toHaveURL(/addon=db&tab=settings|tab=settings.*addon=db/);
      }
      await page.goBack();
      await dialog(page).getByRole("button", { name: "Discard" }).click();
      await expect(storage).toHaveCount(0);
    });
  }

  test("Back then Keep editing leaves the service panel as it was", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop?view=list");
    await page.locator('[data-focus-key="service:api"]').first().click();
    await page.getByRole("tab", { name: "Variables" }).click();
    await page.getByRole("radio", { name: "Raw .env" }).click();
    const raw = page.getByRole("textbox", { name: "Variables as .env" });
    await raw.pressSequentially("not a variable\n");
    await page.goBack();
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await page.waitForTimeout(500);
    await expect(page.getByRole("tab", { name: "Variables", selected: true })).toBeVisible();
    await expect(raw).toHaveValue(/not a variable/);
  });

  test("Back to another tab of the same addon page asks", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop/addons/db?tab=logs");
    await expect(page.getByRole("tab", { name: "Logs", selected: true })).toBeVisible();
    await page.evaluate(() => window.history.pushState(null, "", "/projects/shop/addons/db?tab=settings"));
    const storage = page.getByLabel("Storage").first();
    await storage.fill("70Gi");
    await page.goBack();
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await page.waitForTimeout(500);
    await expect(storage).toHaveValue("70Gi");
    await expect(page).toHaveURL(/tab=settings/);
    await page.goBack();
  });

  test("addon settings have one place to save from", async ({ page }) => {
    await mockApi(page);
    await page.goto("/projects/shop/addons/db?tab=settings");
    await page.getByLabel("Storage").first().fill("70Gi");
    const main = page.getByRole("main");
    await expect(main.getByRole("button", { name: /^Save/ })).toHaveCount(1);
    await expect(main.getByRole("button", { name: /^(Reset|Discard)/ })).toHaveCount(1);
    const sent: unknown[] = [];
    await page.route(/\/api\/projects\/shop\/addons\/(shop-)?db$/, (route) => {
      if (route.request().method() === "GET") return route.fallback();
      sent.push(route.request().postDataJSON());
      return route.fulfill({ json: {} });
    });
    await main.getByRole("button", { name: /^Save/ }).click();
    await expect.poll(() => sent).toEqual([expect.objectContaining({ storageSize: "70Gi" })]);
  });

  test("a new project and a new service ask, and keep a pasted .env out of storage", async ({ page }) => {
    await mockApi(page);
    const home = page.locator('header a[href="/projects"]').first();
    const forms = [
      async () => {
        await page.goto("/projects/new");
        await page.getByText("acme/shop").first().click();
        await page.getByRole("button", { name: /Environment variables/ }).click();
        await page.locator("#import-env").fill("STRIPE_KEY=topsecret");
      },
      async () => {
        await page.goto("/projects/new");
        await page.getByRole("radio", { name: /container image/i }).click();
        await page.locator("#image-env").fill("STRIPE_KEY=topsecret");
      },
      async () => {
        await page.goto("/projects/shop/services/new");
        await page.getByText("acme/shop").first().click();
        await page.getByRole("button", { name: "Edit settings" }).click();
        await page.locator("#svc-name").fill("typed");
      },
    ];
    for (const fill of forms) {
      await fill();
      await home.click();
      await dialog(page).getByRole("button", { name: "Keep editing" }).click();
      const stored = await page.evaluate(() => JSON.stringify({ ...sessionStorage, ...localStorage }));
      expect(stored).not.toContain("topsecret");
      await home.click();
      await dialog(page).getByRole("button", { name: "Discard" }).click();
      await page.waitForURL("**/projects");
    }
  });

  test("an instance secret asks and never reaches storage, even when the session ends", async ({ page }) => {
    page.on("dialog", (d) => void d.accept());
    await mockApi(page);
    await page.goto("/settings/instance-secrets");
    await page.locator("#instance-secret-key").fill("API_KEY");
    await page.locator("#instance-secret-value").fill("topsecret");
    await page.route("**/api/instance-secrets", (route) => route.fulfill({ status: 401, json: { error: "unauthorized" } }));
    await page.locator("#instance-secret-value").press("Enter");
    await page.waitForURL("**/login?next=**");
    expect(await page.evaluate(() => JSON.stringify({ ...sessionStorage, ...localStorage }))).not.toContain("topsecret");
  });

  test("a group's role asks before switching group", async ({ page }) => {
    await mockApi(page);
    await page.goto("/settings/groups");
    const groups = page.getByRole("complementary", { name: "Groups" });
    await groups.getByText("engineering").click();
    const role = page.getByRole("main").locator("section").filter({ hasText: "Instance role" }).first();
    await role.getByRole("button").first().click();
    await expect(page.getByText("Unsaved changes")).toBeVisible();
    await groups.getByText("kuso-admins").click();
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await expect(page.getByText("Unsaved changes")).toBeVisible();
    await page.locator('header a[href="/projects"]').first().click();
    await dialog(page).getByRole("button", { name: "Keep editing" }).click();
    await groups.getByText("kuso-admins").click();
    await dialog(page).getByRole("button", { name: "Discard" }).click();
    await expect(page.getByText("Unsaved changes")).toHaveCount(0);
  });

  for (const [path, field] of [
    ["/settings/usage", "Per vCPU a month"],
    ["/projects/shop/addons/db?tab=settings", "Storage"],
  ]) {
    test(`${path} comes back after signing in again`, async ({ page }) => {
      const asked: string[] = [];
      page.on("dialog", (d) => {
        asked.push(d.type());
        void d.accept();
      });
      await mockApi(page);
      await page.goto(path);
      const input = page.getByRole("main").getByLabel(field).first();
      await expect(input).toBeVisible();
      await page.waitForLoadState("networkidle");
      await input.fill("70");
      let expired = true;
      await page.route("**/api/**", (route) =>
        expired && route.request().method() !== "GET" ? route.fulfill({ status: 401, json: { error: "unauthorized" } }) : route.fallback(),
      );
      await page.getByRole("main").getByRole("button", { name: /^Save/ }).first().click();
      const confirm = dialog(page).getByRole("button", { name: /^(Save|Apply|Change|Resize)/ });
      await page.waitForTimeout(300);
      if (await confirm.count()) await confirm.click();
      await page.waitForURL("**/login?next=**");
      expect(asked).toEqual([]);
      expired = false;
      await page.goto(path);
      await expect(input).toHaveValue("70");
    });
  }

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

test.describe("Home", () => {
  const HOST = "www.customer.test";
  const only = (body: unknown) =>
    (JSON.parse(JSON.stringify(body)) as { metadata?: { name: string }; project?: { metadata: { name: string } } }[]).filter((x) => (x.metadata ?? x.project!.metadata).name === "shop");
  // One healthy project whose web service has a custom domain.
  const open = async (page: Page, domains: (() => object) | number, uptimeState = "up") => {
    await mockApi(page);
    const reply = (path: string, json: unknown) => page.route((u) => u.pathname === path, (route) => route.fulfill({ json }));
    await reply("/api/projects", only(mockReply("/api/projects")));
    const summary = only(mockReply("/api/projects/summary")) as unknown as { environments: { spec: Record<string, unknown> }[] }[];
    for (const e of summary[0]!.environments) if (e.spec.service === "shop-web" && e.spec.kind === "production") e.spec.additionalHosts = [HOST];
    await reply("/api/projects/summary", summary);
    await reply("/api/uptime", {
      enabled: true,
      projects: { shop: ["api", "web", "site", "worker"].map((service) => ({ service, env: "production", state: service === "web" ? uptimeState : "up", url: "", statusCode: 502, since: new Date(Date.now() - 3.6e6).toISOString(), lastCheckedAt: new Date().toISOString() })) },
    });
    await page.route("**/api/domains/status", (route) =>
      typeof domains === "number" ? route.fulfill({ status: domains, json: { error: "down" } }) : route.fulfill({ json: { projects: { shop: [{ service: "web", env: "production", domains: [{ host: HOST, ...domains() }] }] } } }),
    );
    await page.goto("/projects");
    await expect(page.getByRole("heading", { name: "shop" })).toBeVisible();
  };
  const h1 = (page: Page) => page.getByRole("heading", { level: 1 });

  for (const width of [1440, 390]) {
    test(`says a custom domain is broken at ${width}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 });
      let status = { dns: { status: "mismatch" }, tls: { status: "failed" } };
      await open(page, () => status);
      await expect(h1(page)).toHaveText("1 custom domain isn't working");
      await expect(page.getByText(/^0\s*projects live$/)).toBeVisible();
      const row = page.getByRole("list", { name: /need attention/ }).getByRole("link");
      await expect(row).toContainText(HOST);
      await expect(row).toContainText("DNS points elsewhere");
      await expect(row).toHaveAttribute("href", "/projects/shop/services/web?tab=settings#domains");
      status = { dns: { status: "ok" }, tls: { status: "ready" } };
      await page.reload();
      await expect(h1(page)).toHaveText("Everything is up");
      await expect(page.getByText(/^1\s*project live$/)).toBeVisible();
    });
  }

  test("claims nothing about a domain it couldn't read", async ({ page }) => {
    await open(page, 500);
    await expect(h1(page)).toHaveText("No problems found");
    await expect(page.getByText("Couldn't read custom domain status, so a problem there wouldn't show here.")).toBeVisible();
  });

  test("puts what is broken first on a phone", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await open(page, () => ({ dns: { status: "ok" }, tls: { status: "ready" } }), "down");
    const problems = page.getByRole("list", { name: /need attention/ });
    await expect(problems).toHaveCount(1);
    const top = async (l: ReturnType<Page["locator"]>) => (await l.boundingBox())!.y;
    const at = await top(problems);
    expect(at).toBeLessThan(await top(page.getByRole("heading", { name: "Getting started" })));
    expect(at).toBeLessThan(await top(page.getByText(/^0\s*projects live$/)));
  });
});

test("the palette on Home finds an addon of any project without asking each one", async ({ page }) => {
  await mockApi(page);
  const asked: string[] = [];
  page.on("request", (r) => {
    const path = new URL(r.url()).pathname;
    if (/^\/api\/projects\/(shop|internal-tools)(\/|$)/.test(path)) asked.push(path);
  });
  type Item = { project: { metadata: { name: string } }; addons: { metadata: { name: string; labels: Record<string, string> } }[] };
  const summary = JSON.parse(JSON.stringify(mockReply("/api/projects/summary"))) as Item[];
  const shop = summary.find((i) => i.project.metadata.name === "shop")!;
  const db = shop.addons[0]!;
  shop.addons.push({ ...db, metadata: { ...db.metadata, name: "shop-db-staging", labels: { ...db.metadata.labels, "kuso.sislelabs.com/env": "staging" } } });
  await page.route("**/api/projects/summary", (route) => route.fulfill({ json: summary }));
  await page.goto("/projects");
  await expect(page.getByRole("heading", { name: "shop" }).first()).toBeVisible();
  await page.locator("header").getByText("Jump to a project").click();
  await page.getByRole("combobox").fill("db-staging");
  await expect(page.getByRole("option").first()).toContainText("db-staging");
  expect(asked).toEqual([]);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/projects\/shop\/addons\/db-staging/);
});

test("insights lists a failed first build once", async ({ page }) => {
  await mockApi(page);
  await page.goto("/insights");
  const attention = page.locator("section").filter({ has: page.getByRole("heading", { name: /Needs attention/ }) });
  const rows = attention.getByRole("link").filter({ hasText: "internal-tools / reports" });
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText("Remote branch release/2026-q4 not found");
});

test("the live log panel doesn't claim a connection while it reconnects", async ({ page }) => {
  await mockApi(page);
  await page.routeWebSocket(/\/ws\//, (ws) => void ws.close());
  await page.goto("/projects/shop/services/api?tab=logs");
  await page.getByRole("radio", { name: /live/i }).or(page.getByRole("button", { name: /^live/i })).first().click();
  await expect(page.getByText(/Reconnecting to the log stream|Couldn't connect to the log stream/).first()).toBeVisible();
  await expect(page.getByText(/Nothing has been logged since the stream opened/)).toHaveCount(0);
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

test.describe("the raw .env view", () => {
  const vars = Array.from({ length: 10 }, (_, i) => ({ name: `VAR_${i}`, value: `v${i}` }));
  const raw = (page: Page) => page.getByRole("textbox", { name: "Variables as .env" });
  const staged = (page: Page) =>
    page.evaluate(() => {
      const env = JSON.parse(sessionStorage.getItem("kuso.staged.v1") ?? "{}").shop?.web?.env;
      return env ? { set: env.set.map((e: { name: string }) => e.name), unset: env.unset.map((u: { name: string }) => u.name) } : null;
    });
  const addLine = async (page: Page, line: string) => {
    await raw(page).focus();
    await raw(page).evaluate((el: HTMLTextAreaElement) => el.setSelectionRange(el.value.length, el.value.length));
    await page.keyboard.type(`${line}\n`);
  };
  const open = async (page: Page, read: () => unknown = () => vars) => {
    await mockApi(page);
    await page.route(/\/api\/projects\/shop\/services\/web\/env(\?|$)/, async (route) => {
      await new Promise((r) => setTimeout(r, 300));
      return route.fulfill({ json: { envVars: read() } });
    });
    await page.goto("/projects/shop/services/web?tab=variables");
    await page.getByRole("radio", { name: "Raw .env" }).click();
    await expect(raw(page)).toHaveValue(/VAR_0=v0/);
  };

  test("comes back with its text and stages only what was typed", async ({ page }) => {
    await open(page);
    await addLine(page, "ADDED=1");
    await expect.poll(() => staged(page)).toEqual({ set: ["ADDED"], unset: [] });
    for (const leave of [
      async () => {
        await page.getByRole("tab", { name: "Logs" }).click();
        await page.waitForTimeout(400);
        await page.getByRole("tab", { name: "Variables" }).click();
      },
      () => page.reload(),
      async () => {
        await page.locator('header a[href="/projects"]').first().click();
        await page.waitForURL("**/projects");
        await page.goBack();
      },
    ]) {
      await leave();
      await expect(raw(page)).toHaveValue(/ADDED=1[^]*VAR_9=v9/);
      await page.waitForTimeout(500);
      expect(await staged(page)).toEqual({ set: ["ADDED"], unset: [] });
    }
  });

  test("a variable someone adds or removes meanwhile isn't staged", async ({ page }) => {
    await page.clock.install();
    let now = vars;
    let reads = 0;
    await open(page, () => {
      reads++;
      return now;
    });
    await addLine(page, "MINE=1");
    now = [...vars.slice(1), { name: "THEIRS", value: "x" }];
    const before = reads;
    await page.clock.fastForward(120_000);
    await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
    await expect.poll(() => reads).toBeGreaterThan(before);
    await page.waitForTimeout(600);
    await addLine(page, "MORE=2");
    await expect.poll(() => staged(page)).toEqual({ set: ["MINE", "MORE"], unset: [] });
    await page.getByRole("radio", { name: "Table" }).click();
    await expect(page.locator('[data-env-key="THEIRS"]')).toBeVisible();
    await expect(page.locator('[data-env-key="VAR_0"]')).toHaveCount(0);
    expect(await staged(page)).toEqual({ set: ["MINE", "MORE"], unset: [] });
  });

  test("a deploy that removes every variable needs its own yes", async ({ page }) => {
    await open(page);
    await raw(page).fill("");
    await page.getByRole("button", { name: "Review and deploy" }).click();
    const review = page.getByRole("dialog").filter({ hasText: "Review staged changes" });
    await expect(review).toContainText("This removes all 10 variables from web");
    const deploy = review.getByRole("button", { name: "Deploy changes" });
    await expect(deploy).toBeDisabled();
    await review.getByRole("checkbox", { name: "Yes, remove them" }).check();
    await expect(deploy).toBeEnabled();
  });
});

test("the review says when it can't read the current values, and which variable is already gone", async ({ page }) => {
  await mockApi(page);
  let ok = false;
  await page.route(/\/api\/projects\/shop\/services\/web\/env(\?|$)/, (route) =>
    ok ? route.fulfill({ json: { envVars: [{ name: "KEPT", value: "1" }] } }) : route.fulfill({ status: 400, json: { error: "nope" } }),
  );
  await page.addInitScript(() =>
    sessionStorage.setItem(
      "kuso.staged.v1",
      JSON.stringify({ shop: { web: { env: { set: [], unset: [{ name: "GONE", before: "old", sensitive: false }] } } } }),
    ),
  );
  await page.goto("/projects/shop");
  await page.getByRole("button", { name: "Review and deploy" }).click();
  const review = page.getByRole("dialog").filter({ hasText: "Review staged changes" });
  await expect(review).toContainText("current values couldn't be read");
  ok = true;
  await review.getByRole("button", { name: "Try again" }).click();
  await expect(review).toContainText("Already removed");
  await expect(review).not.toContainText("couldn't be read");
});

test("insights shows every section to someone who can't read servers or backups", async ({ page }) => {
  await mockApi(page, { viewer: true });
  await page.goto("/insights");
  for (const name of ["Outliers", "Recent changes"]) await expect(page.getByRole("heading", { name })).toBeVisible();
});

test("dragging the empty board moves it without focusing a card", async ({ page }) => {
  await mockApi(page);
  await page.goto("/projects/shop");
  await expect(page.locator(".react-flow__node").first()).toBeVisible();
  const focusedCard = () => page.evaluate(() => (document.activeElement instanceof HTMLElement ? (document.activeElement.dataset.canvasNode ?? null) : null));
  const spot = await page.evaluate(() => {
    const pane = document.querySelector(".react-flow__pane")!.getBoundingClientRect();
    for (let y = pane.bottom - 40; y > pane.top; y -= 40) {
      for (let x = pane.left + 40; x < pane.right - 200; x += 40) {
        if (document.elementFromPoint(x, y)?.classList.contains("react-flow__pane")) return { x, y };
      }
    }
    return null;
  });
  expect(spot).not.toBeNull();
  const transform = () => page.locator(".react-flow__viewport").evaluate((el) => getComputedStyle(el).transform);
  const before = await transform();
  await page.mouse.move(spot!.x, spot!.y);
  await page.mouse.down();
  expect(await focusedCard()).toBeNull();
  await page.mouse.move(spot!.x + 120, spot!.y - 60, { steps: 6 });
  await page.mouse.up();
  expect(await transform()).not.toBe(before);
  expect(await focusedCard()).toBeNull();
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}/canvas-dragged.png` });
  // The skip link and a closing panel still land on a card.
  await page.evaluate(() => {
    const root = document.getElementById("canvas-root")!;
    root.blur();
    root.focus();
  });
  expect(await focusedCard()).not.toBeNull();
});

test("canvas cards hold every combination of lines without overlapping", async ({ page }) => {
  test.slow();
  await page.setViewportSize({ width: 1600, height: 1000 });
  await mockApi(page);
  const states: Record<string, { status: object; uptime?: string }> = {
    live: { status: { state: "running", ready: true } },
    silent: { status: { state: "running", ready: true }, uptime: "down" },
    degraded: { status: { state: "degraded", ready: true, replicas: { ready: 1, desired: 2, max: 3 } } },
    crashing: { status: { state: "crashlooping", ready: false, stateDetail: "back-off restarting failed container" } },
    stuck: { status: { state: "stuck", ready: false, stateDetail: "The server is low on disk, so the container can't be placed" } },
    rolling: { status: { state: "deploying", ready: true } },
    "rollout-failing": { status: { state: "rollout_failing", ready: true } },
    asleep: { status: { state: "sleeping", ready: true } },
  };
  const names: string[] = [];
  const parts = (name: string) => ({ state: name.replace(/-[01]{3}$/, ""), flags: name.slice(-3) });
  for (const s of Object.keys(states)) for (let i = 0; i < 8; i++) names.push(`${s}-${i.toString(2).padStart(3, "0")}`);
  const labels = (service: string) => ({ "kuso.sislelabs.com/project": "shop", "kuso.sislelabs.com/service": service, "kuso.sislelabs.com/env": "production" });
  const envs = names.map((n) => ({
    metadata: { name: `shop-${n}-production`, labels: labels(n) },
    spec: { project: "shop", service: `shop-${n}`, kind: "production", branch: "main", host: `${n}.example.com`, tlsEnabled: true, additionalHosts: parts(n).flags[2] === "1" ? [`${n}.shop.test`] : [] },
    status: { imageTag: "a1b2c3d", lastDeployedAt: new Date().toISOString(), replicas: { ready: 1, desired: 1, max: 3 }, ...states[parts(n).state].status },
  }));
  const services = names.map((n) => ({ metadata: { name: `shop-${n}`, labels: { "kuso.sislelabs.com/service": n } }, spec: { project: "shop", runtime: "dockerfile", port: 8080 } }));
  const flagged = (i: number) => names.filter((n) => parts(n).flags[i] === "1");
  const json = (path: RegExp, body: unknown) => page.route(path, (route) => route.fulfill({ json: body }));
  await json(/\/api\/projects\/shop$/, { project: { metadata: { name: "shop" }, spec: {} }, services, environments: envs });
  await json(/\/api\/projects\/shop\/(addons|crons)$/, []);
  await json(/\/api\/projects\/shop\/builds\/latest/, Object.fromEntries(flagged(0).map((n) => [n, { id: "b1", serviceName: `shop-${n}`, branch: "main", commitSha: "deadbeef", status: "failed" }])));
  await json(/\/api\/projects\/shop\/errors\/summary/, { since: "24h", services: Object.fromEntries(flagged(1).map((n) => [n, { occurrences: 1700, groups: 3, lastSeen: "" }])) });
  await json(/\/api\/projects\/shop\/vulns/, {
    mode: "report",
    images: flagged(1).map((n) => ({ ownerKind: "service", project: "shop", service: n, env: "production", scan: { status: "succeeded", counts: { critical: 12, high: 0, medium: 0, low: 0, unknown: 0, fixableCritical: 12, fixableHigh: 0 } } })),
  });
  await json(/\/api\/domains\/status$/, {
    projects: { shop: flagged(2).map((n) => ({ service: n, env: "production", domains: [{ host: `${n}.shop.test`, dns: { status: "mismatch" }, tls: { status: "active" } }] })) },
  });
  await json(/\/api\/projects\/shop\/uptime/, {
    enabled: true,
    services: names.filter((n) => states[parts(n).state].uptime).map((n) => ({ service: n, env: `shop-${n}-production`, state: "down", url: "", statusCode: 502 })),
  });
  await page.goto("/projects/shop");
  const cards = page.locator(".react-flow__node");
  await expect(cards).toHaveCount(names.length);
  await expect(page.getByRole("link", { name: /^DNS points elsewhere for/ })).toHaveCount(names.length / 2);
  const faults = () =>
    cards.evaluateAll((els) => {
      const out: string[] = [];
      const boxes = els.map((el) => ({ id: el.getAttribute("data-id") ?? "", el, r: el.getBoundingClientRect() }));
      boxes.forEach((a, i) => {
        for (const b of boxes.slice(i + 1)) {
          if (a.r.left < b.r.right - 1 && b.r.left < a.r.right - 1 && a.r.top < b.r.bottom - 1 && b.r.top < a.r.bottom - 1) out.push(`${a.id} overlaps ${b.id}`);
        }
        const card = a.el.querySelector("[data-node-context]")!;
        const edge = card.getBoundingClientRect();
        for (const c of card.querySelectorAll("p, span, a, button")) {
          const r = c.getBoundingClientRect();
          if (r.width === 0 || c.closest(".sr-only, .react-flow__handle, [data-canvas-node]")) continue;
          if (r.right > edge.right + 1 || r.bottom > edge.bottom + 1) out.push(`${a.id} spills: ${c.textContent}`);
        }
      });
      return out;
    });
  await page.waitForTimeout(500);
  expect(await faults()).toEqual([]);
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}/canvas.png` });
  await page.getByRole("button", { name: /smaller cards|compact/i }).click();
  await page.waitForTimeout(500);
  expect(await faults()).toEqual([]);
  if (process.env.SHOT) await page.screenshot({ path: `${process.env.SHOT}/canvas-compact.png` });
});

test("a tab whose code didn't load says so in place, and loads on a retry", async ({ page }) => {
  await mockApi(page);
  await page.goto("/projects/shop/services/api");
  await expect(page.getByRole("tab", { name: "Metrics" })).toBeVisible();
  await page.waitForLoadState("networkidle");
  await page.route("**/_next/static/chunks/*.js", (route) => route.abort());
  await page.getByRole("tab", { name: "Metrics" }).click();
  const panel = page.getByRole("tabpanel");
  await expect(panel).toContainText("This tab couldn't load");
  await expect(panel.getByRole("button", { name: "Reload page" })).toBeVisible();
  await expect(page.getByRole("tab", { name: "Metrics" })).toBeVisible();
  await panel.getByRole("button", { name: "Try again" }).click();
  await page.waitForTimeout(1500);
  await expect(panel).toContainText("This tab couldn't load");
  await page.unroute("**/_next/static/chunks/*.js");
  await panel.getByRole("button", { name: "Try again" }).click();
  await expect(panel).not.toContainText("This tab couldn't load");
  await expect(panel).toContainText("Requests");
});

test("a link to a build that was cleaned up says so", async ({ page }) => {
  await mockApi(page);
  await page.goto("/projects/shop/services/api?tab=deployments&build=shop-api-gone");
  await expect(page.getByText("The build this link points to isn't in the list any more")).toBeVisible();
  await page.goto("/projects/shop/services/api?tab=deployments&build=shop-api-3");
  await expect(page.locator("#build-row-shop-api-3")).toBeVisible();
  await expect(page.getByText("The build this link points to")).toHaveCount(0);
});

test("a phone shows the whole reason a service is failing", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockApi(page);
  await page.route("**/api/projects/shop/uptime", (route) =>
    route.fulfill({ json: { enabled: true, services: [{ service: "web", env: "shop-web-production", state: "down", statusCode: 502, url: "" }] } }),
  );
  await page.goto("/projects/shop/services/web?tab=logs");
  const reason = page.getByRole("alert").getByText("Its uptime check fails (HTTP 502)");
  await expect(reason).toBeVisible();
  expect(await reason.evaluate((el) => el.scrollHeight <= el.clientHeight + 1 && el.clientWidth > 200)).toBe(true);
});

test("without the Navigation API, Forward then Keep editing stays on the page", async ({ page }) => {
  await page.addInitScript(() => Object.defineProperty(window, "navigation", { value: undefined }));
  await mockApi(page);
  await page.goto("/projects");
  await page.locator('a[href="/projects/shop"]').first().click();
  await page.waitForURL("**/projects/shop");
  await page.locator('a[href="/projects/shop/settings"]').first().click();
  const description = page.getByLabel("Description").first();
  await expect(description).toBeVisible();
  await page.locator('header a[href="/projects"]').first().click();
  await page.waitForURL("**/projects");
  await page.goBack();
  await description.fill("typed");
  const dialog = page.getByRole("alertdialog");
  for (const delta of [1, -1, 1, -2]) {
    await page.evaluate((d) => window.history.go(d), delta);
    await dialog.getByRole("button", { name: "Keep editing" }).click();
    await page.waitForTimeout(300);
    await expect(page, `after ${delta}`).toHaveURL(/\/projects\/shop\/settings$/);
    await expect(description).toHaveValue("typed");
  }
  await page.evaluate(() => window.history.forward());
  await dialog.getByRole("button", { name: "Discard" }).click();
  await page.waitForURL("**/projects");
});
