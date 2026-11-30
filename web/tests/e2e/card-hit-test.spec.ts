import { expect, test } from "@playwright/test";

// A project card is one big link with smaller controls on top. This asks
// the browser what a pointer at each control would hit, for a running and
// a stopped project (a stopped plate is dimmed, which changes stacking).
const project = (name: string, stopped: boolean) => ({
  project: { metadata: { name }, spec: {} },
  services: ["web", "api", "worker", "mailer", "search", "queue", "docs", "admin"].map((s) => ({
    metadata: { name: `${name}-${s}`, labels: { "kuso.sislelabs.com/project": name, "kuso.sislelabs.com/service": s } },
    spec: { project: name, runtime: "dockerfile", stopped },
  })),
  environments: [],
  addons: [],
});

test("every control on a project card can be clicked", async ({ page }) => {
  const items = [project("shop", false), project("parked", true)];
  const replies: Record<string, unknown> = {
    "/api/auth/session": {
      isAuthenticated: true,
      userId: "u1",
      username: "admin",
      role: "admin",
      permissions: ["settings:admin", "projects:create"],
      userGroups: ["kuso-admins"],
    },
    "/api/users/profile": { id: "u1", username: "admin", role: "admin", adminAll: true, permissions: ["settings:admin", "projects:create"] },
    "/api/projects": items.map((i) => i.project),
    "/api/projects/summary": items,
    "/api/me/project-prefs": { prefs: [] },
    "/api/github/repos": [],
  };
  await page.route("**/api/**", (route) => {
    const body = replies[new URL(route.request().url()).pathname];
    return body === undefined
      ? route.fulfill({ status: 404, json: { error: "not mocked" } })
      : route.fulfill({ json: body });
  });
  await page.goto("/projects");
  await expect(page.locator("article")).toHaveCount(2);
  await expect(page.getByRole("link", { name: /^admin,/ })).toHaveCount(2);

  for (const card of await page.locator("article").all()) {
    await card.scrollIntoViewIfNeeded();
    await card.hover({ position: { x: 4, y: 4 } });
    const covered = await card.evaluate((el) =>
      Array.from(el.querySelectorAll<HTMLElement>("a, button"))
        .filter((c) => !c.hasAttribute("data-card-link") && c.getClientRects().length > 0)
        .flatMap((c) => {
          const r = c.getBoundingClientRect();
          const hit = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
          return hit && (hit === c || c.contains(hit)) ? [] : [c.getAttribute("aria-label") ?? c.innerText];
        }),
    );
    expect(covered).toEqual([]);
    // The rest of the card still opens the project.
    const plate = await card.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return document.elementFromPoint(r.x + 8, r.y + 8)?.hasAttribute("data-card-link") ?? false;
    });
    expect(plate).toBe(true);
  }
});
