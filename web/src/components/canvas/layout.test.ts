import { describe, expect, it } from "vitest";
import type { Edge, Node } from "@xyflow/react";
import { autoLayout, makeRoomForGrownCards } from "./layout";

const node = (id: string): Node => ({ id, position: { x: 0, y: 0 }, data: {} });
const service = (id: string): Node => ({ ...node(id), type: "service" });
const edge = (source: string, target: string): Edge => ({ id: `${source}->${target}`, source, target });

describe("autoLayout", () => {
  it("places nodes the same way whatever order they arrive in", () => {
    const nodes = ["svc:p-web", "svc:p-api", "svc:p-worker", "addon:p-db", "addon:p-cache"].map(node);
    const edges = [edge("addon:p-db", "svc:p-api"), edge("addon:p-cache", "svc:p-web"), edge("addon:p-db", "svc:p-worker")];
    const pos = (ns: Node[]) => Object.fromEntries(ns.map((n) => [n.id, n.position]));

    const a = pos(autoLayout(nodes, edges));
    const b = pos(autoLayout([...nodes].reverse(), [...edges].reverse()));
    expect(b).toEqual(a);
  });

  it("leaves room for a card's extra lines", () => {
    const heights = { "svc:p-a": 236, "svc:p-b": 120 };
    const laid = autoLayout(["svc:p-a", "svc:p-b", "svc:p-c"].map(service), [], heights);
    const byY = [...laid].sort((a, b) => a.position.y - b.position.y);
    byY.slice(1).forEach((n, i) => {
      const above = byY[i];
      expect(n.position.y).toBeGreaterThanOrEqual(above.position.y + ((heights as Record<string, number>)[above.id] ?? 140) + 32);
    });
  });
});

describe("makeRoomForGrownCards", () => {
  const at = (id: string, x: number, y: number): Node => ({ ...service(id), position: { x, y } });
  const ys = (nodes: Node[]) => Object.fromEntries(nodes.map((n) => [n.id, n.position.y]));

  it("pushes the cards under a grown one down in turn, and only those", () => {
    const placed = [at("svc:p-a", 0, 0), at("svc:p-b", 0, 144), at("svc:p-c", 0, 288), at("svc:p-d", 900, 144)];
    expect(ys(makeRoomForGrownCards(placed, { "svc:p-a": 240 }))).toEqual({ "svc:p-a": 0, "svc:p-b": 256, "svc:p-c": 392, "svc:p-d": 144 });
    expect(makeRoomForGrownCards(placed, {})).toEqual(placed);
  });
  it("leaves cards the user put on top of each other", () => {
    const placed = [at("svc:p-a", 0, 0), at("svc:p-b", 20, 60)];
    expect(makeRoomForGrownCards(placed, { "svc:p-a": 240 })).toEqual(placed);
  });
});
