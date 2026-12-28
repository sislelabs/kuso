import { describe, expect, it } from "vitest";
import { imageTag } from "./status";

describe("imageTag", () => {
  it.each([
    ["r:5000/shop/web:v2", "v2"],
    ["r:5000/shop/web:v2@sha256:0123456789abcdef", "v2"],
    ["r:5000/shop/web@sha256:0123456789abcdef", "0123456789ab"],
    ["r:5000/shop/web:latest@sha256:0123456789abcdef", "0123456789ab"],
    ["r:5000/shop/web", undefined],
  ])("%s", (ref, want) => {
    expect(imageTag(ref)).toBe(want);
  });
});
