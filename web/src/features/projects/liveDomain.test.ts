import { describe, expect, it } from "vitest";
import { customDomainProblem, liveUrlFallback } from "./liveDomain";
import type { KusoEnvironment } from "@/types/projects";

const d = (dns: string, tls: string) => ({ host: "shop.example.com", dns: { status: dns }, tls: { status: tls } });

describe("customDomainProblem", () => {
  it("says why a custom domain can't answer", () => {
    expect(customDomainProblem(d("unresolved", "missing"))).toEqual({ text: "No DNS record found", tone: "warning" });
    expect(customDomainProblem(d("mismatch", "ready"))).toEqual({ text: "DNS points elsewhere", tone: "warning" });
    expect(customDomainProblem(d("ok", "failed"))).toEqual({ text: "Certificate failed", tone: "warning" });
    expect(customDomainProblem(d("ok", "issuing"))?.tone).toBe("info");
  });
  it("has nothing against a serving domain or one that couldn't be checked", () => {
    expect(customDomainProblem(d("ok", "ready"))).toBeUndefined();
    expect(customDomainProblem(d("proxied", "external"))).toBeUndefined();
    expect(customDomainProblem(d("skipped", "unknown"))).toBeUndefined();
    expect(customDomainProblem(undefined)).toBeUndefined();
  });
});

describe("liveUrlFallback", () => {
  const env = {
    metadata: { name: "shop-web-production", labels: { "kuso.sislelabs.com/env": "production" } },
    spec: { service: "shop-web", host: "web-shop.kuso.example.com", additionalHosts: ["shop.example.com"] },
  } as unknown as KusoEnvironment;
  it("offers the auto host only when the URL is the custom domain", () => {
    expect(liveUrlFallback(env, "https://shop.example.com")).toEqual({
      customHost: "shop.example.com",
      fallbackUrl: "https://web-shop.kuso.example.com",
      envSegment: "production",
    });
    expect(liveUrlFallback(env, "https://web-shop.kuso.example.com")).toBeUndefined();
    expect(liveUrlFallback(env, undefined)).toBeUndefined();
  });
});
