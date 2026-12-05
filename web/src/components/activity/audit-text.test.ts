import { describe, expect, it } from "vitest";
import { auditActionLabel, humanizeAuditMessage } from "./audit-text";

const names: Record<string, string> = { eee9027aff71396f0c8d1f2f841bd6c1: "dana" };
const nameOf = (id: string) => names[id] ?? null;

describe("auditActionLabel", () => {
  it("maps known ids and words-ifies unknown ones", () => {
    expect(auditActionLabel("service.terminal")).toBe("Opened a terminal");
    expect(auditActionLabel("user.instance-role.update")).toBe("Changed a user's role");
    expect(auditActionLabel("widget.frob_now")).toBe("Widget frob now");
    expect(auditActionLabel("token.revoke")).toBe("Revoked a token");
    expect(auditActionLabel("user.create")).toBe("Created a user");
    expect(auditActionLabel("invite.create")).toBe("Created an invite");
    expect(auditActionLabel("service.applyChanges")).toBe("Applied staged changes");
    expect(auditActionLabel("")).toBe("Event");
  });

  it("names the typed route actions", () => {
    expect(auditActionLabel("service.env.set")).toBe("Set a variable");
    expect(auditActionLabel("service.shared_vars.set")).toBe("Changed a service's shared variables");
    expect(auditActionLabel("need.undismiss")).toBe("Showed a dismissed item again");
    expect(auditActionLabel("build.start")).toBe("Started a build");
  });
});

describe("humanizeAuditMessage", () => {
  it("resolves user ids and keeps unknown ones as details", () => {
    const m = humanizeAuditMessage(
      "project.grant.add",
      'granted user id=4e6283a5342079e9ee8cb23bbc67e64d access to project "shop" with role "viewer" (grant id=01936b604e989251)',
      nameOf,
    );
    expect(m.text).toBe('granted user 4e6283a5… access to project "shop" with role "viewer"');
    expect(m.details).toEqual(["grant id=01936b604e989251", "user id=4e6283a5342079e9ee8cb23bbc67e64d"]);
    expect(
      humanizeAuditMessage("x", 'set instance role of user id=eee9027aff71396f0c8d1f2f841bd6c1 to "editor"', nameOf).text,
    ).toBe('set instance role of dana to "editor"');
  });

  it("moves kube internals to details", () => {
    const m = humanizeAuditMessage(
      "build.rollback",
      "rolled production back to build shop-api-c850e9b0ef35-mw883yzn (env CR shop-api-production, force=false)",
      nameOf,
    );
    expect(m.text).toBe("rolled production back to build shop-api-c850e9b0ef35-mw883yzn");
    expect(m.details).toEqual(["env CR shop-api-production, force=false"]);
    expect(
      humanizeAuditMessage("addon.backup_run", "manual backup started for addon demo/demo-db job=demo-db-backup-1", nameOf),
    ).toEqual({ text: "manual backup started for addon demo/demo-db", details: ["job=demo-db-backup-1"] });
    expect(humanizeAuditMessage("addon.sql_query", "[sha256:a9c9] SELECT 1", nameOf)).toEqual({
      text: "SELECT 1",
      details: ["sha256:a9c9"],
    });
  });

  // r9h UX-4: a typed route row showed "DELETE /api/projects/…", and an
  // undo showed the internal "patch" summary and revision id.
  it("keeps route paths, patch summaries and revision ids out of the text", () => {
    expect(humanizeAuditMessage("staged.delete", "DELETE /api/projects/ux/staged/ux", nameOf)).toEqual({
      text: "",
      details: ["DELETE /api/projects/ux/staged/ux"],
    });
    expect(
      humanizeAuditMessage("revision.undo", 'undid service change "patch" in staging (revision 0193a7c2f1e4)', nameOf),
    ).toEqual({ text: "undid a settings change in staging", details: ["revision 0193a7c2f1e4"] });
  });

  it("tidies secret messages and action echoes", () => {
    expect(humanizeAuditMessage("secret.set", 'set key="STRIPE_SECRET_KEY" env="" (value redacted)', nameOf).text).toBe(
      "set STRIPE_SECRET_KEY (value redacted)",
    );
    expect(humanizeAuditMessage("deployhook.enable", "deployhook.enable for noapp/web-ui", nameOf).text).toBe("noapp/web-ui");
  });
});

describe("route-named audit rows", () => {
  it("reads the method and route as a sentence", () => {
    expect(auditActionLabel("api PUT /api/projects/{project}/services/{service}/env")).toBe("Changed variables");
    expect(auditActionLabel("api POST /api/projects/{project}/services")).toBe("Created a service");
    expect(auditActionLabel("api POST /api/projects")).toBe("Created a project");
    expect(auditActionLabel("api DELETE /api/projects/{project}/services/{service}/domains/{host}")).toBe(
      "Deleted a domain",
    );
    expect(auditActionLabel("api POST /api/projects/{project}/services/{service}/restart")).toBe("Restarted");
    expect(auditActionLabel("api PUT /api/projects/{project}/staged/{service}")).toBe("Staged a change");
    expect(auditActionLabel("api PATCH /api/config/settings")).toBe("Changed settings");
    expect(auditActionLabel("api POST /api/projects/{project}/status")).toBe("Ran status");
  });

  it("moves the raw method and path out of the message", () => {
    const m = humanizeAuditMessage(
      "api PUT /api/projects/{project}/services/{service}/env",
      "PUT /api/projects/shop/services/web/env",
      nameOf,
    );
    expect(m).toEqual({ text: "", details: ["PUT /api/projects/shop/services/web/env"] });
  });
});
