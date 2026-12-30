import { describe, expect, it } from "vitest";
import { cases } from "@/test/cases";
import type { KusoService } from "@/types/projects";
import { fromSvc } from "./_primitives";
import { buildServicePatch } from "./buildServicePatch";
import { formatVerifyChecks, parseVerifyChecks } from "./verifyChecks";

const withVerify = (verify: KusoService["spec"]["verify"]) =>
  fromSvc({ metadata: { name: "p-web" }, spec: { verify } } as unknown as KusoService);

describe("deploy check settings", () => {
  it("round-trips the checks through the one-per-line form", () => {
    const checks = [{ path: "/checkout", status: 200, contains: "Add to cart" }, { path: "/health" }];
    const text = formatVerifyChecks(checks);
    expect(text).toBe("/checkout=200#Add to cart\n/health");
    expect(parseVerifyChecks(text)).toEqual({ checks });
  });

  it("keeps a check's timeout, and every field of a line left alone", () => {
    const stored = [{ path: "/slow", status: 200, timeoutSeconds: 25 }, { path: "/a", contains: "x\ny " }];
    const text = formatVerifyChecks(stored);
    expect(text.split("\n")[0]).toBe("/slow=200 25s");
    expect(parseVerifyChecks(`${text}\n/new 5s#ok`, stored)).toEqual({
      checks: [...stored, { path: "/new", timeoutSeconds: 5, contains: "ok" }],
    });
    expect(parseVerifyChecks("/slow 31s")).toHaveProperty("error");
  });

  it("keeps quotes typed around the expected text", () => {
    const parsed = parseVerifyChecks('/health#"healthy"');
    expect(parsed).toEqual({ checks: [{ path: "/health", contains: '"healthy"' }] });
    expect(formatVerifyChecks([{ path: "/health", contains: '"healthy"' }])).toBe('/health#"healthy"');
    expect(parseVerifyChecks('/a#"x\\ny"')).toEqual({ checks: [{ path: "/a", contains: "x\ny" }] });
  });

  it("refuses", () => cases(["checkout", "/x=abc", "//evil"], (line) => {
    expect("error" in parseVerifyChecks(line)).toBe(true);
  }));

  it("sends only what changed", () => {
    const base = withVerify({ window: "2m", checks: [{ path: "/" }] });
    expect(buildServicePatch(base, base, {})).toEqual({ body: {} });
    const res = buildServicePatch({ ...base, verifyGuard: true }, base, {});
    expect("body" in res && res.body.verify).toEqual({ guard: true });
    const checks = buildServicePatch({ ...base, verifyChecks: "/a=204\n" }, base, {});
    expect("body" in checks && checks.body.verify).toEqual({ checks: [{ path: "/a", status: 204 }] });
  });

  it("refuses a watch time it can't read", () => {
    const base = withVerify(undefined);
    expect(buildServicePatch({ ...base, verifyWindow: "two minutes" }, base, {})).toHaveProperty("error");
  });
});
