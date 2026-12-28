import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { createdAddonKeys } from "./api";
import { CONN_KEYS, takeovers } from "./connKeys";

describe("CONN_KEYS", () => {
  it("matches the server's connKeys", () => {
    const go = readFileSync(path.resolve(__dirname, "../../../../server-go/internal/addons/mount_conflict.go"), "utf8");
    const block = /var connKeys = map\[string\]\[\]string\{\n([\s\S]*?)\n\}\n/.exec(go)?.[1] ?? "";
    const server = Object.fromEntries(
      [...block.matchAll(/"(\w+)":\s*\{([^}]*)\}/g)].map(([, kind, keys]) => [kind, [...keys.matchAll(/"(\w+)"/g)].map((m) => m[1])]),
    );
    expect(server).toEqual(CONN_KEYS);
  });
});

describe("takeovers", () => {
  const fromDb = CONN_KEYS.postgres.map((name) => ({ name, source: "addon-secret", addon: "db" }));

  it("names every variable a second database of the kind would replace", () => {
    expect(takeovers("postgres", CONN_KEYS.postgres, fromDb, [{ name: "db", kind: "postgres" }])).toEqual([
      { from: "db", keys: [...CONN_KEYS.postgres], partial: false },
    ]);
  });

  it("finds the shared variables of different kinds", () => {
    const redis = CONN_KEYS.redis.map((name) => ({ name, source: "addon-secret", addon: "cache" }));
    expect(takeovers("vk", CONN_KEYS.valkey, [...fromDb, ...redis], [])).toEqual([
      { from: "cache", keys: ["REDIS_HOST", "REDIS_PASSWORD", "REDIS_PORT", "REDIS_URL"], partial: true },
    ]);
  });

  it("leaves out a variable the service sets itself, and an addon with nothing in common", () => {
    expect(takeovers("mysql", CONN_KEYS.mysql, [{ name: "DATABASE_URL" }], [{ name: "db", kind: "postgres" }])).toEqual([]);
    expect(takeovers("cache", CONN_KEYS.redis, fromDb, [{ name: "db", kind: "postgres" }])).toEqual([]);
  });

  it("says when the service keeps a reference of its own to the old addon", () => {
    const ref = { name: "REPORTS_URL", valueFrom: { secretKeyRef: { name: "shop-db-conn", key: "DATABASE_URL" } } };
    expect(takeovers("db2", CONN_KEYS.postgres, [...fromDb, ref], [])[0].partial).toBe(true);
  });

  it("counts a connected addon whose variables haven't arrived yet", () => {
    expect(takeovers("db2", ["DATABASE_URL"], [], [{ name: "db", kind: "postgres" }])).toEqual([{ from: "db", keys: ["DATABASE_URL"], partial: true }]);
  });
});

describe("createdAddonKeys", () => {
  it("counts the DIRECT_URL the server adds to an external DATABASE_URL", () => {
    expect(createdAddonKeys({ kind: "postgres", externalCredentials: { DATABASE_URL: "postgres://x" } })).toEqual(["DATABASE_URL", "DIRECT_URL"]);
    expect(createdAddonKeys({ kind: "redis", externalCredentials: { REDIS_URL: "redis://x" } })).toEqual(["REDIS_URL"]);
  });
});
