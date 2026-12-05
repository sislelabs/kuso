import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { buildBlock } from "./buildBlock";
import type { KusoServiceSpec } from "@/types/projects";

const repo = { url: "https://github.com/acme/shop" };

describe("buildBlock", () => {
  it("blocks what the server refuses to build", () => {
    expect(buildBlock({ runtime: "image", repo })?.kind).toBe("image");
    expect(buildBlock({ runtime: "worker", fromService: "api", repo })).toMatchObject({ kind: "worker", source: "api" });
    expect(buildBlock({ runtime: "buildpacks", repo })?.kind).toBe("buildpacks");
    expect(buildBlock({ runtime: "dockerfile" }, "")?.kind).toBe("no-repo");
  });
  it("treats a worker running its own image like an image service", () => {
    expect(buildBlock({ runtime: "worker", image: { repository: "ghcr.io/acme/jobs" } })?.kind).toBe("image");
    expect(buildBlock({ runtime: "worker", fromService: "api", image: { repository: "x" } })?.kind).toBe("worker");
  });
  it("lets everything else through, and anything not loaded yet", () => {
    for (const runtime of ["dockerfile", "nixpacks", "static"] as const) expect(buildBlock({ runtime, repo }, "")).toBeUndefined();
    expect(buildBlock({ runtime: "dockerfile" }, repo.url)).toBeUndefined();
    expect(buildBlock({ runtime: "dockerfile" })).toBeUndefined();
    expect(buildBlock(undefined)).toBeUndefined();
  });

  it("covers every runtime the server's build preflight refuses", () => {
    const server = readFileSync(path.resolve(__dirname, "../../../../server-go/internal/builds/builds.go"), "utf8");
    const refused = [
      ...server.matchAll(/svcCR\.Spec\.(?:Runtime == "(\w+)"|(RegistryImage)\(\))[^{]*\{\n\t\treturn nil, false, fmt\.Errorf\("%w: /g),
    ].map((m) => (m[2] ? "image" : m[1]));
    expect(refused).toEqual(["image", "worker", "buildpacks"]);
    for (const runtime of refused as KusoServiceSpec["runtime"][]) {
      expect(buildBlock({ runtime, fromService: "api", repo }, repo.url)).toBeDefined();
    }
  });
});

describe("controls that start a build", () => {
  it("ask buildBlock first", () => {
    const src = path.resolve(__dirname, "../..");
    // Deploys a staged source change, which only buildable services stage.
    const exempt = ["components/staged/applyStaged.ts"];
    const out = readdirSync(src, { recursive: true, encoding: "utf8" })
      .filter((p) => /\.tsx?$/.test(p) && !/\.test\.tsx?$/.test(p) && !p.startsWith("features/services/") && !exempt.includes(p))
      .filter((p) => {
        const text = readFileSync(path.join(src, p), "utf8");
        return /\b(useTriggerBuild|triggerBuild)\(/.test(text) && !/\b(buildBlock|canRedeploy)\(/.test(text);
      });
    expect(out).toEqual([]);
  });
});
