import { beforeEach, expect, it } from "vitest";
import { __resetStagedForTests, getStagedState, stageSettings } from "@/features/staged/store";
import type { KusoService } from "@/types/projects";
import { stagePort } from "./stagePort";

const svc = { metadata: { name: "shop-api" }, spec: { port: 81 } } as unknown as KusoService;

beforeEach(() => __resetStagedForTests());

it("stages the port over the deployed one and keeps other staged settings", () => {
  stageSettings("shop", "api", { fields: { command: "x" }, base: { command: "" } });
  stagePort({ project: "shop", service: "api", svc, port: 80 });
  expect(getStagedState().shop?.api?.settings).toEqual({
    fields: { command: "x", port: "80" },
    base: { command: "", port: "81" },
  });
});
