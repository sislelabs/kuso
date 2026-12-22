import { describe, expect, it } from "vitest";
import { filterFindings, parseExpiryDays, safeHttpUrl, shouldPollScan, sortFindings } from "./logic";
import type { Severity, VulnFinding, VulnScanStatus } from "./types";

const f = (vulnId: string, severity: Severity, extra: Partial<VulnFinding> = {}): VulnFinding => ({
  vulnId,
  severity,
  pkgName: "pkg",
  pkgType: "debian",
  installedVersion: "1.0",
  ignored: false,
  ...extra,
});

describe("sortFindings", () => {
  it("orders by severity, then fixable first, then id", () => {
    const out = sortFindings([
      f("CVE-3", "LOW"),
      f("CVE-2", "CRITICAL"),
      f("CVE-1", "CRITICAL", { fixedVersion: "1.1" }),
      f("CVE-4", "UNKNOWN"),
      f("CVE-0", "HIGH"),
    ]);
    expect(out.map((x) => x.vulnId)).toEqual(["CVE-1", "CVE-2", "CVE-0", "CVE-3", "CVE-4"]);
  });
});

describe("filterFindings", () => {
  const all = [
    f("A", "CRITICAL", { fixedVersion: "2" }),
    f("B", "CRITICAL"),
    f("C", "HIGH", { fixedVersion: "2", ignored: true }),
    f("D", "LOW"),
  ];
  const ids = (xs: VulnFinding[]) => xs.map((x) => x.vulnId);

  it("empty severity set means all", () => {
    expect(ids(filterFindings(all, { severities: new Set(), fixableOnly: false, showIgnored: true }))).toEqual([
      "A",
      "B",
      "C",
      "D",
    ]);
  });

  it("applies severity, fixable and ignored filters together", () => {
    const sev = new Set<Severity>(["CRITICAL", "HIGH"]);
    expect(ids(filterFindings(all, { severities: sev, fixableOnly: true, showIgnored: true }))).toEqual(["A", "C"]);
    expect(ids(filterFindings(all, { severities: sev, fixableOnly: true, showIgnored: false }))).toEqual(["A"]);
  });

  it("finds every word of a query in the id, package or title", () => {
    const xs = [f("CVE-2026-1", "LOW", { pkgName: "openssl", title: "Out-of-bounds read" }), f("CVE-2026-2", "LOW", { pkgName: "zlib" })];
    const find = (query: string) => ids(filterFindings(xs, { severities: new Set(), fixableOnly: false, showIgnored: true, query }));
    expect(find("OpenSSL bounds")).toEqual(["CVE-2026-1"]);
    expect(find("2026-2")).toEqual(["CVE-2026-2"]);
    expect(find("openssl zlib")).toEqual([]);
    expect(find("  ")).toHaveLength(2);
  });

  it("treats a blank fixedVersion as not fixable", () => {
    const xs = [f("E", "HIGH", { fixedVersion: " " })];
    expect(filterFindings(xs, { severities: new Set(), fixableOnly: true, showIgnored: true })).toEqual([]);
  });
});

describe("parseExpiryDays", () => {
  it("blank means no expiry", () => {
    expect(parseExpiryDays("  ")).toEqual({ ok: true, days: undefined });
  });
  it("accepts the 1..365 bounds", () => {
    expect(parseExpiryDays("1")).toEqual({ ok: true, days: 1 });
    expect(parseExpiryDays("365")).toEqual({ ok: true, days: 365 });
  });
  it.each(["0", "366", "1.5", "-3", "30d", "abc"])("rejects %s", (raw) => {
    expect(parseExpiryDays(raw).ok).toBe(false);
  });
});

describe("shouldPollScan", () => {
  const scan = (id: number, status: VulnScanStatus) => ({ id, status });
  it("polls while queued or running", () => {
    expect(shouldPollScan(scan(1, "queued"), null)).toBe(true);
    expect(shouldPollScan(scan(1, "running"), null)).toBe(true);
    expect(shouldPollScan(scan(1, "succeeded"), null)).toBe(false);
  });
  it("keeps polling until the requested scan appears, then stops when it settles", () => {
    expect(shouldPollScan(scan(4, "succeeded"), 5)).toBe(true);
    expect(shouldPollScan(null, 5)).toBe(true);
    expect(shouldPollScan(scan(5, "failed"), 5)).toBe(false);
  });
});

describe("safeHttpUrl", () => {
  it("only lets http(s) through", () => {
    expect(safeHttpUrl("https://avd.aquasec.com/nvd/cve-2024-1")).toBe("https://avd.aquasec.com/nvd/cve-2024-1");
    expect(safeHttpUrl("http://example.com/x")).toBe("http://example.com/x");
    expect(safeHttpUrl("javascript:alert(1)")).toBeUndefined();
    expect(safeHttpUrl("data:text/html,hi")).toBeUndefined();
    expect(safeHttpUrl("/relative")).toBeUndefined();
    expect(safeHttpUrl(undefined)).toBeUndefined();
  });
});
