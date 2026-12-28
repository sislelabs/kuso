import { describe, expect, it } from "vitest";
import { formFromSpec, sectionDirty, sectionPatch } from "./settingsForm";

const base = formFromSpec({
  description: "shop",
  baseDomain: "shop.example.com",
  defaultRepo: { url: "https://github.com/acme/shop", defaultBranch: "main" },
  previews: { enabled: false, ttlDays: 7 },
  requestLimits: { maxConcurrent: 500 },
});

describe("project settings cards", () => {
  it("sends only the changed fields of the saved card", () => {
    const form = { ...base, description: " Storefront ", alwaysOn: true };
    expect(sectionDirty("general", form, base)).toBe(true);
    expect(sectionDirty("scaling", form, base)).toBe(true);
    expect(sectionDirty("previews", form, base)).toBe(false);
    expect(sectionPatch("general", form, base)).toEqual({ ok: true, body: { description: "Storefront" } });
    expect(sectionPatch("scaling", form, base)).toEqual({ ok: true, body: { alwaysOn: true } });
  });

  it("sends the preview gates only when they changed", () => {
    const form = { ...base, previewsSkipDrafts: true, previewsLabel: " preview " };
    expect(sectionPatch("previews", form, base)).toEqual({
      ok: true,
      body: { previews: { skipDrafts: true, requireLabel: "preview" } },
    });
    expect(sectionPatch("previews", { ...base, previewsEnabled: true }, base)).toEqual({ ok: true, body: { previews: { enabled: true } } });
    // A TTL past the input's own range (set by kuso.yml) survives other edits.
    const long = formFromSpec({ previews: { enabled: true, ttlDays: 90 } });
    expect(sectionPatch("previews", { ...long, previewsLabel: "preview" }, long)).toEqual({
      ok: true,
      body: { previews: { requireLabel: "preview" } },
    });
  });

  it("sends branch envs whole, keeping max, and checks the idle days", () => {
    const seeded = formFromSpec({ previews: { branchEnvs: { pattern: "agent/*", max: 4 }, reclaimAfterDays: 0 } });
    expect(seeded.reclaimDays).toBe("0");
    expect(sectionPatch("previews", { ...seeded, branchEnvsTtl: "48h" }, seeded)).toEqual({
      ok: true,
      body: { previews: { branchEnvs: { pattern: "agent/*", ttl: "48h", max: 4 } } },
    });
    expect(sectionPatch("previews", { ...base, reclaimDays: "3" }, base)).toEqual({
      ok: true,
      body: { previews: { reclaimAfterDays: 3 } },
    });
    expect(sectionPatch("previews", { ...base, reclaimDays: "1.5" }, base).ok).toBe(false);
    expect(sectionPatch("previews", { ...base, reclaimDays: "" }, base).ok).toBe(false);
  });

  it("clears the default repo when its URL is emptied", () => {
    const form = { ...base, repoURL: "" };
    expect(sectionPatch("general", form, base)).toEqual({ ok: true, body: { clearDefaultRepo: true } });
  });

  it("rejects a malformed limit with the field's name", () => {
    const form = { ...base, limitRate: "1.5" };
    expect(sectionPatch("scaling", form, base)).toEqual({
      ok: false,
      error: "Requests per second must be a whole number, or -1 for no limit.",
    });
    const ok = sectionPatch("scaling", { ...base, limitRate: "-1", limitMaxConcurrent: "" }, base);
    expect(ok).toEqual({ ok: true, body: { requestLimits: { maxConcurrent: 0, ratePerSecond: -1, burst: 0 } } });
  });
});

describe("a default branch without a repository", () => {
  it("is refused instead of being dropped", () => {
    const none = formFromSpec({});
    expect(sectionPatch("general", { ...none, repoBranch: "trunk" }, none)).toMatchObject({ ok: false });
    expect(sectionPatch("general", { ...base, repoURL: "", repoBranch: "" }, base)).toEqual({ ok: true, body: { clearDefaultRepo: true } });
  });
});

describe("an emptied default branch", () => {
  it("is refused while a repository stays, because the server would keep the old one", () => {
    expect(sectionPatch("general", { ...base, repoBranch: " " }, base)).toMatchObject({ ok: false });
    const noBranch = { ...base, repoBranch: "" };
    expect(sectionPatch("general", { ...noBranch, repoURL: "https://github.com/acme/new" }, noBranch).ok).toBe(true);
  });
});
