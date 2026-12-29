import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { defineConfig } from "vitest/config";

// Unit tests of pure modules in a node environment: no jsdom, no component
// rendering. The Playwright suite (playwright.config.ts) is separate.

// A file that mocks a module or changes a global gets a process to itself.
// The rest share workers, which spares each of them the imports.
const alone = /\bvi\.|\bprocess\.env\b|\bglobalThis\b|\blocalStorage\b/;
const files = readdirSync(path.join(__dirname, "src"), { recursive: true, encoding: "utf8" })
  .filter((f) => /\.test\.tsx?$/.test(f))
  .map((f) => path.posix.join("src", f.split(path.sep).join("/")));
const isAlone = (f: string) => alone.test(readFileSync(path.join(__dirname, f), "utf8"));

export default defineConfig({
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  test: {
    environment: "node",
    projects: [
      { extends: true, test: { name: "pure", include: files.filter((f) => !isAlone(f)), pool: "threads", isolate: false } },
      { extends: true, test: { name: "alone", include: files.filter(isAlone) } },
    ],
  },
});
