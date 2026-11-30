import { expect, it } from "vitest";
import { fillCommand } from "./fix-command";

it("fills every placeholder and leaves other text alone", () => {
  expect(fillCommand("kuso project service set <project> <service> --cap-add X && kuso logs <project> <service>", "shop", "web")).toBe(
    "kuso project service set shop web --cap-add X && kuso logs shop web",
  );
  expect(fillCommand("RUN echo <tag>", "shop", "web")).toBe("RUN echo <tag>");
});
