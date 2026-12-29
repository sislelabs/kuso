import { expect, test, type Page } from "@playwright/test";
import { MOCK_ERROR, mockApi, ROUTES } from "./mock-api";

// Every page against a populated, then a failing, mocked API. Needs the
// export behind the SPA fallback (project routes are client-resolved):
//   pnpm build
//   (cd ../server-go && go run ./cmd/uipreview -dist ../web/out -upstream http://127.0.0.1:9 -addr :3199)
//   KUSO_E2E_BASE_URL=http://localhost:3199 KUSO_E2E_CHANNEL=chrome pnpm test:e2e:desktop
test.skip(!process.env.KUSO_E2E_BASE_URL, "needs the built export, see the comment above");

// "Good" is under 0.1 (web.dev/cls).
const CLS_BUDGET = 0.1;
const REPLY_SPREAD_MS = 450;

declare global {
  interface Window {
    __shift: number;
    __shifted: string[];
  }
}

async function recordShifts(page: Page) {
  await page.addInitScript(() => {
    window.__shift = 0;
    window.__shifted = [];
    interface Shift extends PerformanceEntry {
      value: number;
      hadRecentInput: boolean;
      sources: { node?: Node; previousRect: DOMRectReadOnly; currentRect: DOMRectReadOnly }[];
    }
    new PerformanceObserver((list) => {
      for (const e of list.getEntries() as Shift[]) {
        if (e.hadRecentInput) continue;
        window.__shift += e.value;
        for (const s of e.sources.slice(0, 2)) {
          const el = s.node instanceof Element ? s.node : s.node?.parentElement;
          window.__shifted.push(`${e.value.toFixed(3)} ${el?.outerHTML.slice(0, 90) ?? ""} y ${s.previousRect.y}→${s.currentRect.y}`);
        }
      }
    }).observe({ type: "layout-shift", buffered: true });
  });
}

const frames = (page: Page) => page.evaluate(() => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => done()))));

const settled = async (page: Page) => {
  await page.waitForLoadState("networkidle");
  await frames(page);
};

const layoutProblems = (page: Page) =>
  page.evaluate(() => {
    const bad: string[] = [];
    const over = document.documentElement.scrollWidth - document.documentElement.clientWidth;
    if (over > 0) bad.push(`the page scrolls ${over}px sideways`);
    const headings = Array.from(document.querySelectorAll("h1")).filter((h) => h.getClientRects().length > 0 && h.textContent);
    if (headings.length !== 1) bad.push(`${headings.length} visible h1`);
    for (const n of document.querySelectorAll("[data-identity]")) {
      if (n.clientWidth > 0 && n.scrollWidth > n.clientWidth + 1) bad.push(`cut: ${n.textContent} (${n.clientWidth} of ${n.scrollWidth}px)`);
    }
    return bad;
  });

// Loaded at the widest and the narrowest layout; the ones in between are the
// loaded page resized.
for (const [width, height, also] of [
  [1440, 900, [1024, 768]],
  [390, 844, []],
] as const) {
  test.describe(`layout at ${width}px`, () => {
    test.use({ viewport: { width, height } });
    for (const route of ROUTES) {
      test(`${route} keeps its place while it loads`, async ({ page }) => {
        await recordShifts(page);
        await mockApi(page, { maxDelayMs: REPLY_SPREAD_MS });
        await page.goto(route);
        await settled(page);
        const got = await page.evaluate(() => ({ shift: window.__shift, moved: window.__shifted }));
        await expect(page.getByText("This view failed to render")).toHaveCount(0);
        expect(got.shift, got.moved.join("\n")).toBeLessThan(CLS_BUDGET);
        for (const w of [width, ...also]) {
          if (w !== width) {
            await page.setViewportSize({ width: w, height });
            await frames(page);
          }
          // Polled: a resized page lays out again over a few frames.
          await expect.poll(() => layoutProblems(page), { message: `at ${w}px`, timeout: 3000 }).toEqual([]);
        }
      });
    }
  });
}

test.describe("on a phone, when the slow reads land last", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  const shiftOf = async (page: Page, route: string) => {
    await page.goto(route);
    await settled(page);
    const got = await page.evaluate(() => ({ shift: window.__shift, moved: window.__shifted }));
    expect(got.shift, got.moved.join("\n")).toBeLessThan(CLS_BUDGET);
  };

  for (const traffic of ["idle", "unavailable"]) {
    test(`metrics keep their place when traffic is ${traffic}`, async ({ page }) => {
      await recordShifts(page);
      await mockApi(page);
      await page.route("**/timeseries*", async (route) => {
        await new Promise((r) => setTimeout(r, 1200));
        return route.fulfill({ json: { env: "x", range: "1h", step: "60s", series: { requests: [], errors: [], p95ms: [] }, traffic } });
      });
      await shiftOf(page, "/projects/shop/services/api?tab=metrics");
    });
  }

  test("insights keep their place while the attention list fills", async ({ page }) => {
    await recordShifts(page);
    await mockApi(page);
    await page.route(/\/api\/projects\/summary/, async (route) => {
      await new Promise((r) => setTimeout(r, 4000));
      return route.fallback();
    });
    const certProblems = Array.from({ length: 8 }, (_, i) => ({ project: "shop", host: `www${i}.shop.example.com`, problem: "DNS points elsewhere" }));
    await page.route(/\/api\/insights(\?|$)/, (route) =>
      route.fulfill({ json: { range: "24h", stepSeconds: 1800, since: "", until: "", requestsAvailable: true, usageAvailable: true, services: [], deploys: [], failedBuilds: [], certProblems } }),
    );
    await shiftOf(page, "/insights");
    await expect(page.getByRole("heading", { name: "Outliers" })).toBeVisible();
  });
});

// Pages that read nothing, or whose reads only add to a working form.
const NO_DATA = new Set(["/projects/new", "/projects/shop/services/new", "/settings/import", "/settings/import-compose", "/projects/shop"]);
// Served from the summary and project reads the mock keeps up.
const FROM_KEPT = new Set(["/projects/shop/addons/db?tab=settings", "/projects/shop/services/api?tab=logs"]);

test.describe("when every read fails", () => {
  for (const route of ROUTES.filter((r) => !NO_DATA.has(r) && !FROM_KEPT.has(r))) {
    test(`${route} says so`, async ({ page }) => {
      await mockApi(page, {
        failData: true,
        // The page inside a project can't render without the project itself.
        keep: (p) => /^\/api\/projects(\/summary|\/[\w-]+(\/services(\/[\w-]+(\/envs)?)?|\/envs|\/addons)?)?$/.test(p),
      });
      await page.goto(route);
      // A peek opens beside main, so look at the whole page.
      const main = page.locator("body");
      await expect(main.getByText(new RegExp(`${MOCK_ERROR}|(couldn|can)['’]t (be )?(load|read|check|reach)|failed to load`, "i")).filter({ visible: true }).first()).toBeVisible({
        timeout: 20_000,
      });
      // Nothing here knows enough to offer setting it up again.
      await expect(main.getByRole("button", { name: /^(Create GitHub App|Connect GitHub)\b/ })).toHaveCount(0);
    });
  }
});

// axe-core isn't a dependency: point KUSO_E2E_AXE at an axe.min.js
// (e.g. from `npm pack axe-core`) to run this part.
const AXE = process.env.KUSO_E2E_AXE;

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`axe in ${colorScheme}`, () => {
    test.skip(!AXE, "set KUSO_E2E_AXE to an axe.min.js");
    test.use({ viewport: { width: 1440, height: 900 }, colorScheme });
    for (const route of ROUTES) {
      test(`${route} has no axe violations`, async ({ page }) => {
        await mockApi(page);
        await page.goto(route);
        await settled(page);
        await page.addScriptTag({ path: AXE! });
        const violations = await page.evaluate(async () => {
          const axe = (window as unknown as { axe: { run: (ctx: Document, o: object) => Promise<{ violations: { id: string; nodes: { target: string[]; failureSummary?: string }[] }[] }> } }).axe;
          const r = await axe.run(document, { runOnly: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"] });
          return r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => `${n.target.join(" ")} ${n.failureSummary?.split("\n")[1]?.trim() ?? ""}`).join(" | ")}`);
        });
        expect(violations).toEqual([]);
      });
    }
  });
}

// Their own token and password are the only things a viewer may change.
// "Back to projects" only links away from a page they can't use.
const VIEWER_MAY = /^(Issue token|Save|Change|Back to projects)$/;

test.describe("for a viewer", () => {
  for (const route of ROUTES) {
    test(`${route} offers nothing the server would refuse`, async ({ page }) => {
      await mockApi(page, { viewer: true });
      await page.goto(route);
      await settled(page);
      await expect(page.getByText("This view failed to render")).toHaveCount(0);
      const offered = await page
        .locator('main [data-slot="button"]:is([data-variant="primary"], [data-variant="default"], [data-variant="destructive"])')
        .evaluateAll((all) =>
          all
            .filter((b) => b.getClientRects().length > 0 && !b.matches(":disabled, [aria-disabled=true]"))
            .map((b) => b.textContent?.trim() ?? ""),
        );
      expect(offered.filter((t) => !VIEWER_MAY.test(t))).toEqual([]);
    });
  }
});

// Every modal surface: with it open, no number of Tab or Shift+Tab presses
// may put focus on the page behind it.
const MODALS: { name: string; route: string; width?: number; open?: (page: Page) => Promise<void> }[] = [
  { name: "service peek", route: "/projects/shop?service=api" },
  { name: "service peek at 1024", route: "/projects/shop?service=api", width: 1024 },
  { name: "addon peek", route: "/projects/shop?addon=db" },
  {
    name: "cron editor",
    route: "/projects/shop/services/api?tab=crons",
    open: (page) => page.getByRole("button", { name: /^Edit cron/ }).first().click(),
  },
  { name: "project logs sheet", route: "/projects/shop", open: (page) => page.getByRole("button", { name: "Search logs" }).click() },
  {
    name: "confirm dialog",
    route: "/projects/shop/services/api",
    open: async (page) => {
      await page.getByRole("button", { name: "More service actions" }).click();
      await page.getByRole("button", { name: /^Restart/ }).click();
    },
  },
  { name: "settings sheet", route: "/settings/config", width: 390, open: (page) => page.locator('main button[aria-haspopup="dialog"]:has(.lucide-chevrons-up-down)').click() },
  { name: "alerts sheet", route: "/projects", width: 390, open: (page) => page.getByRole("navigation", { name: "Primary" }).getByRole("button", { name: /^Notifications/ }).click() },
];

test.describe("an open panel", () => {
  for (const m of MODALS) {
    test(`${m.name} keeps Tab and Shift+Tab inside`, async ({ page }) => {
      await page.setViewportSize({ width: m.width ?? 1440, height: m.width && m.width < 500 ? 844 : 900 });
      await mockApi(page);
      await page.goto(m.route);
      await settled(page);
      await m.open?.(page);
      const dialog = page.locator('[role="dialog"]').filter({ visible: true }).last();
      await expect(dialog).toBeVisible();
      await page.waitForTimeout(400);
      for (const key of ["Shift+Tab", "Tab"]) {
        const seen = new Set<string>();
        // Once around is enough: focus is back on the first control.
        for (let i = 0, first = ""; i < 40; i++) {
          await page.keyboard.press(key);
          // Past the last control focus sits on base-ui's guard until the
          // next animation frame, which a busy machine draws late.
          await page
            .waitForFunction(() => !document.activeElement?.hasAttribute("data-base-ui-focus-guard"), undefined, { timeout: 5000 })
            .catch(() => {});
          const at = await dialog.evaluate((d) => {
            const a = document.activeElement;
            const label = `${a?.tagName} ${(a?.getAttribute("aria-label") ?? a?.textContent ?? "").trim().slice(0, 40) || a?.outerHTML.slice(0, 80)}`;
            return { inside: !!a && d.contains(a), label };
          });
          expect(at.inside, `${key} #${i + 1} reached ${at.label}`).toBe(true);
          seen.add(at.label);
          if (i === 0) first = at.label;
          else if (at.label === first && seen.size > 1) break;
        }
        expect(seen.size, `${key} moves between controls`).toBeGreaterThan(1);
      }
    });
  }
});

test("the shell's output reaches a screen reader", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await mockApi(page);
  await page.goto("/projects/shop/services/api?tab=shell");
  await expect(page.locator(".xterm-accessibility-tree")).toHaveCount(1, { timeout: 15_000 });
  await expect(page.locator(".xterm [aria-live]")).toHaveCount(1);
  await expect(page.locator(".xterm-accessibility-tree")).toContainText("[kuso]", { timeout: 15_000 });
});

test.describe("with a side panel open", () => {
  test("at 1440 the top bar stays in reach", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await mockApi(page);
    await page.goto("/projects/shop?service=api");
    await settled(page);
    const reachable = await page.evaluate(() =>
      Array.from(document.querySelectorAll<HTMLElement>("header [role=group][aria-label='Global actions'] button"))
        .filter((b) => b.getClientRects().length > 0)
        .map((b) => {
          const r = b.getBoundingClientRect();
          const hit = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
          return { name: b.getAttribute("aria-label") ?? b.textContent?.trim(), hit: !!hit && b.contains(hit) };
        }),
    );
    expect(reachable.length).toBeGreaterThan(0);
    expect(reachable.filter((b) => !b.hit)).toEqual([]);
  });

  test("with reduced motion it appears without sliding", async ({ page }) => {
    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.addInitScript(() => {
      const w = window as unknown as { __slide: number[] };
      w.__slide = [];
      const tick = () => {
        const panel = document.querySelector('[role="dialog"][aria-modal="true"] > div');
        if (panel) w.__slide.push(new DOMMatrix(getComputedStyle(panel).transform).m41);
        if (w.__slide.length < 30) requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    });
    await mockApi(page);
    await page.goto("/projects/shop?service=api");
    await settled(page);
    const xs = await page.evaluate(() => (window as unknown as { __slide: number[] }).__slide);
    // At most the one frame before the first paint sits off-screen.
    expect(xs.filter((x) => x > 0 && x < 896), xs.join(" ")).toEqual([]);
  });

  test("at 1024 the canvas strip beside it is blurred", async ({ page }) => {
    await page.setViewportSize({ width: 1024, height: 768 });
    await mockApi(page);
    await page.goto("/projects/shop?service=api");
    await settled(page);
    const filter = await page.locator('[role="dialog"][aria-modal="true"] > button[aria-label="Close"]').evaluate((b) => getComputedStyle(b).backdropFilter);
    expect(filter).toContain("blur");
  });
});

test.describe("a menu of actions", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  for (const [route, trigger] of [
    ["/projects/shop/services/api", "More service actions"],
    ["/projects", "Account menu"],
  ] as const) {
    test(`${trigger} moves with the arrow keys`, async ({ page }) => {
      await mockApi(page);
      await page.goto(route);
      await settled(page);
      await page.getByRole("button", { name: trigger }).focus();
      await page.keyboard.press("Enter");
      const popup = page.locator('[data-slot="popover-content"]');
      await expect(popup).toBeVisible();
      const focused = () => page.evaluate(() => document.activeElement?.textContent?.trim().slice(0, 30) ?? "");
      const seen: string[] = [];
      for (const key of ["ArrowDown", "ArrowDown", "ArrowUp", "End", "Home"]) {
        await page.keyboard.press(key);
        await expect(popup).toBeVisible();
        expect(await popup.evaluate((p) => p.contains(document.activeElement)), `${key} stays in the menu`).toBe(true);
        seen.push(await focused());
      }
      expect(seen[0], "ArrowDown moves").not.toEqual(seen[1]);
      expect(seen[2], "ArrowUp goes back").toEqual(seen[0]);
      expect(seen[3], "End goes elsewhere").not.toEqual(seen[4]);
    });
  }
});

test.describe("at 400% zoom (320x256)", () => {
  test.use({ viewport: { width: 320, height: 256 } });
  for (const route of ["/projects", "/projects/shop/services/api", "/settings/config"]) {
    test(`${route} leaves most of the height to the page`, async ({ page }) => {
      await mockApi(page);
      await page.goto(route);
      await settled(page);
      const chrome = await page.evaluate(() => {
        const top = document.getElementById("main")?.getBoundingClientRect().top ?? 0;
        const bottom = document.querySelector("nav[aria-label='Primary']")?.getBoundingClientRect().height ?? 0;
        return top + bottom;
      });
      expect(chrome, "px of fixed chrome").toBeLessThanOrEqual(256 * 0.25);
      await expect(page.getByRole("button", { name: /^(Search|Open command palette)/i }).filter({ visible: true }).first()).toBeVisible();
      await expect(page.getByRole("button", { name: /^Notifications/ }).filter({ visible: true }).first()).toBeVisible();
    });
  }
});

test.describe("a side panel handing over to its page", () => {
  test.use({ viewport: { width: 1440, height: 900 } });
  for (const [route, tab, page] of [
    ["/projects/shop?service=api", "Logs", /\/services\/api\?/],
    ["/projects/shop?service=api", "Settings", /\/services\/api\?/],
  ] as const) {
    test(`${route} keeps focus on ${tab}`, async ({ page: p }) => {
      await mockApi(p);
      await p.goto(route);
      await settled(p);
      await p.getByRole("tab", { name: tab }).focus();
      await p.keyboard.press("Enter");
      await p.waitForURL(page);
      await expect(p.getByRole("tab", { name: tab, selected: true })).toBeFocused();
    });
  }
});
