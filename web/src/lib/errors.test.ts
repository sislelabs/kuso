import { beforeEach, describe, expect, it, vi } from "vitest";

const sonner = vi.hoisted(() => ({ error: vi.fn() }));
vi.mock("sonner", () => ({ toast: Object.assign(vi.fn(), sonner) }));

import { ApiError } from "./api-client";
import { describeError, isHumanMessage, toastError } from "./errors";

const FB = "Couldn't save the rule";
const err = (status: number, body: unknown) => new ApiError(status, body, `${status} Status`);

describe("describeError", () => {
  it("maps a fetch TypeError to the network sentence", () => {
    expect(describeError(new TypeError("Failed to fetch"), FB)).toBe(
      "Couldn't reach the kuso server. Check your connection and try again.",
    );
  });

  it("maps an abort to a cancelled sentence", () => {
    const e = new Error("aborted");
    e.name = "AbortError";
    expect(describeError(e, FB)).toMatch(/took too long/);
  });

  it("401 always says the session expired, whatever the body", () => {
    expect(describeError(err(401, { error: "unauthorized" }), FB)).toBe(
      "Your session has expired. Sign in again to continue.",
    );
    expect(describeError(err(401, { error: "token signature invalid" }), FB)).toMatch(/session has expired/);
  });

  it("403 generic and with a human reason", () => {
    expect(describeError(err(403, { error: "forbidden" }), FB)).toMatch(/^You don't have permission to do that\. Ask an admin/);
    expect(describeError(err(403, { error: "missing permission secrets:read" }), FB)).toBe(
      "You don't have permission to do that: missing permission secrets:read.",
    );
  });

  it("404 bare vs specific", () => {
    expect(describeError(err(404, { error: "not found" }), FB)).toMatch(/no longer exists/);
    expect(describeError(err(404, { error: "service demo/api not found" }), FB)).toBe("Service demo/api not found.");
  });

  it("409 keeps the human conflict message", () => {
    expect(describeError(err(409, "addon demo/db already exists"), FB)).toBe("Addon demo/db already exists.");
    expect(describeError(err(409, { error: "conflict" }), FB)).toMatch(/changed this at the same time/);
  });

  it("413 / 422 / 400 / 429", () => {
    expect(describeError(err(413, ""), FB)).toMatch(/too large/);
    expect(describeError(err(422, { error: "unprocessable entity" }), FB)).toMatch(/weren't accepted/);
    expect(describeError(err(422, { error: "cron expression must have 5 fields" }), FB)).toBe(
      "Cron expression must have 5 fields.",
    );
    expect(describeError(err(400, { error: "bad request: invalid character 'x' looking for value" }), FB)).toMatch(
      /weren't accepted/,
    );
    expect(describeError(err(429, ""), FB)).toMatch(/Too many requests/);
  });

  it("5xx: generic sentence; 502-504 say restarting; raw internals hidden", () => {
    expect(describeError(err(503, "<html>bad gateway</html>"), FB)).toMatch(/may be restarting/);
    expect(describeError(err(500, { error: "kube: patch: context deadline exceeded" }), FB)).toBe(
      "The kuso server hit an unexpected error. Try again; if it keeps happening, check the server logs.",
    );
    expect(describeError(err(500, { error: "registry is full" }), FB)).toMatch(/unexpected error.*\(Registry is full\)$/);
  });

  it("shows kuso's own reason on a 502-504, and not a proxy's", () => {
    expect(describeError(err(502, { error: "test send failed: post: lookup hook.invalid: no such host", code: "internal" }), FB)).toBe(
      "Test send failed: post: lookup hook.invalid: no such host.",
    );
    expect(describeError(err(502, { error: "test send failed: dial tcp 10.0.0.1:443: connection refused" }), FB)).toMatch(/connection refused/);
    expect(describeError(err(503, { error: "no S3 storage is configured" }), FB)).toBe("No S3 storage is configured.");
    expect(describeError(err(502, { error: "bad gateway" }), FB)).toMatch(/may be restarting/);
    expect(describeError(err(502, "upstream connect error"), FB)).toMatch(/may be restarting/);
  });

  it("falls back for unknown shapes", () => {
    expect(describeError(undefined, FB)).toBe(FB);
    expect(describeError({ weird: true }, FB)).toBe(FB);
    expect(describeError(new Error(""), FB)).toBe(FB);
    expect(describeError("plain words", FB)).toBe("Plain words.");
  });
});

describe("long server messages", () => {
  const refusal =
    "forbidden: changing production needs the project admin role. Project editors can deploy shop and change its other environments. " +
    "Ask a project admin of shop, or make the change outside production: kuso env set shop web FEATURE_X=on --env staging. " +
    "It can't be sent for approval: FEATURE_X holds a secret value, and a change request never stores one; ask a project admin to set it, " +
    "or propose a reference such as ${{ addon.KEY }}";

  it("shows the production rule's refusal whole, however long", () => {
    expect(refusal.length).toBeGreaterThan(400);
    const msg = describeError(err(403, { error: refusal, code: "production_admin_required", proposable: false }), FB);
    expect(msg).toMatch(/^Changing production needs the project admin role\./);
    expect(msg).toContain("propose a reference such as ${{ addon.KEY }}.");
  });

  it("clips any other long human message at a sentence instead of hiding it", () => {
    const long = `${"The volume is still attached to a pod that is shutting down. ".repeat(10)}Try again later`;
    const msg = describeError(err(409, { error: long }), FB);
    expect(msg).toMatch(/^The volume is still attached/);
    expect(msg.length).toBeLessThanOrEqual(401);
    expect(msg.endsWith("…")).toBe(true);
  });
});

describe("isHumanMessage", () => {
  it("rejects status-text fallbacks and plumbing", () => {
    expect(isHumanMessage("500 Internal Server Error")).toBe(false);
    expect(isHumanMessage("dial tcp 10.0.0.1:443: connection refused")).toBe(false);
    expect(isHumanMessage("Internal")).toBe(false);
    expect(isHumanMessage("x".repeat(2001))).toBe(false);
    expect(isHumanMessage("domain already used by gadgets/web")).toBe(true);
  });
});

describe("toastError", () => {
  beforeEach(() => sonner.error.mockClear());

  it("headline is the fallback, detail is the description", () => {
    toastError(new TypeError("Failed to fetch"), FB);
    expect(sonner.error).toHaveBeenCalledWith(
      FB,
      expect.objectContaining({ description: expect.stringMatching(/Couldn't reach/) }),
    );
  });

  it("offers Retry only when the failure is retryable", () => {
    const retry = vi.fn();
    toastError(err(503, ""), FB, { retry });
    const opts503 = sonner.error.mock.calls[0][1] as { action?: { label: string; onClick: () => void } };
    expect(opts503.action?.label).toBe("Retry");
    opts503.action?.onClick();
    expect(retry).toHaveBeenCalled();

    toastError(err(403, { error: "forbidden" }), FB, { retry });
    const opts403 = sonner.error.mock.calls[1][1] as { action?: unknown };
    expect(opts403.action).toBeUndefined();
  });

  it("omits a description that would repeat the headline", () => {
    toastError(undefined, FB);
    const opts = sonner.error.mock.calls[0][1] as { description?: string };
    expect(opts.description).toBeUndefined();
  });
});

describe("a reason behind wrap prefixes", () => {
  const volume =
    'projects: invalid: volume "data" is ReadWriteOnce, so only one replica can use it, but the service scales to 5; set min and max replicas to 1 (kuso service set --replicas 1 --max-replicas 1), or use a ReadWriteMany volume';

  it("is shown, without the prefixes", () => {
    expect(describeError(err(400, { error: volume }), FB)).toMatch(/^Volume "data" is ReadWriteOnce, so only one replica/);
    expect(describeError(err(400, { error: `patch service: ${volume}` }), FB)).toMatch(/^Volume "data"/);
    expect(describeError(err(400, { error: `bad request: ${volume}` }), FB)).toMatch(/^Volume "data"/);
  });

  it("keeps a colon that is part of the reason", () => {
    expect(describeError(err(400, { error: "port: must be a number" }), FB)).toBe("Port: must be a number.");
    expect(describeError(err(404, { error: "not found" }), FB)).toMatch(/no longer exists/);
  });

  it("doesn't call a wrong password a missing permission", () => {
    expect(describeError(err(403, { error: "current password incorrect" }), FB)).toBe("Current password incorrect.");
  });
});
