import { describe, expect, it } from "vitest";
import { channelDraft } from "./channelDraft";

const base = { name: "ops", type: "email", events: [] as string[], cfg: { host: "smtp.a.com", password: "***" } };

describe("channelDraft", () => {
  it("keeps the edited fields and leaves connection secrets out", () => {
    const form = {
      name: "ops-team",
      type: "webhook",
      events: ["build.failed"],
      cfg: { host: "smtp.b.com", password: "hunter2", url: "https://hooks.example.com/T0KEN", secret: "s1", botToken: "b1", token: "t1", user: "u1" },
    };
    const draft = channelDraft("c1", form, base);
    expect(draft).toEqual({
      id: "c1",
      form: { name: "ops-team", type: "webhook", events: ["build.failed"], cfg: { host: "smtp.b.com" } },
      secretsDropped: true,
    });
    expect(JSON.stringify(draft)).not.toMatch(/hunter2|T0KEN|s1|b1|t1|u1/);
  });

  it("does not ask for a secret that was not touched", () => {
    expect(channelDraft(null, { ...base, name: "x" }, base).secretsDropped).toBe(false);
  });
});
