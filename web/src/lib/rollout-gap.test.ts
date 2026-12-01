import { expect, it } from "vitest";
import { stopsFirst } from "./rollout-gap";
import { serviceBlast, summaryFor, volumesBlast } from "./blast-radius";

it("only a disk one pod can write to forces the old pod to stop first", () => {
  expect(stopsFirst(undefined)).toBe(false);
  expect(stopsFirst([{ accessMode: "ReadWriteMany" }])).toBe(false);
  expect(stopsFirst([{}])).toBe(true);
  expect(stopsFirst([{ accessMode: "ReadWriteMany" }, { accessMode: "ReadWriteOnce" }])).toBe(true);
});

it("never promises the old pod stays up when it stops first", () => {
  expect(summaryFor("warn", true)).not.toMatch(/stays up/);
  expect(summaryFor("warn")).toMatch(/stays up/);
  expect(serviceBlast("healthcheck", true)?.message).not.toMatch(/keep serving/);
  expect(serviceBlast("displayName", true)).toEqual(serviceBlast("displayName"));
  expect(volumesBlast([], [{ name: "data" }]).message).toMatch(/stops before/);
});
