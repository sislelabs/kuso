import { describe, expect, it } from "vitest";
import { ADDON_NODE_CHROME, addonNodeWidth, assignPorts, detour, roundedPath, facingSides, slotsFor, nextInDirection, readingOrder, serviceNodeWidth, smallNodeWidth, type Box } from "./geometry";

const box = (id: string, x: number, y: number, w = 200, h = 100): Box => ({ id, x, y, w, h });

// Two columns: addons on the left, services on the right.
//   db    api
//   cache web
const grid = [box("db", 0, 0), box("api", 400, 0), box("cache", 0, 200), box("web", 400, 220)];

describe("nextInDirection", () => {
  it("moves to the neighbour in the pressed direction", () => {
    expect(nextInDirection(grid, "db", "right")).toBe("api");
    expect(nextInDirection(grid, "db", "down")).toBe("cache");
    expect(nextInDirection(grid, "web", "left")).toBe("cache");
    expect(nextInDirection(grid, "web", "up")).toBe("api");
  });

  it("prefers the box straight ahead over a nearer diagonal one", () => {
    const boxes = [box("a", 0, 0), box("diag", 250, 150), box("ahead", 600, 0)];
    expect(nextInDirection(boxes, "a", "right")).toBe("ahead");
  });

  it("stays put at the edge of the graph", () => {
    expect(nextInDirection(grid, "db", "left")).toBeNull();
    expect(nextInDirection(grid, "db", "up")).toBeNull();
    expect(nextInDirection(grid, "nope", "up")).toBeNull();
  });
});

describe("readingOrder", () => {
  it("reads rows top to bottom, left to right, tolerating small offsets", () => {
    expect(readingOrder(grid).map((b) => b.id)).toEqual(["db", "api", "cache", "web"]);
  });
});

describe("facingSides", () => {
  it("connects side by side boxes on their facing vertical sides", () => {
    expect(facingSides(grid[0], grid[1])).toEqual({ source: "right", target: "left" });
    expect(facingSides(grid[1], grid[0])).toEqual({ source: "left", target: "right" });
  });

  it("connects stacked boxes top to bottom", () => {
    expect(facingSides(box("a", 0, 0), box("b", 20, 300))).toEqual({ source: "bottom", target: "top" });
    expect(facingSides(box("b", 20, 300), box("a", 0, 0))).toEqual({ source: "top", target: "bottom" });
  });

  it("keeps a diagonal neighbour on horizontal sides", () => {
    expect(facingSides(box("a", 0, 0), box("b", 400, 300))).toEqual({ source: "right", target: "left" });
  });
});

describe("serviceNodeWidth", () => {
  it("keeps short names at the base width and widens for longer ones up to a cap", () => {
    expect(serviceNodeWidth("web")).toBe(280);
    const mid = serviceNodeWidth("notification-dispatcher-worker");
    expect(mid).toBeGreaterThan(280);
    expect(mid).toBeLessThan(380);
    expect(serviceNodeWidth("x".repeat(80))).toBe(380);
  });
});

describe("smallNodeWidth", () => {
  it("keeps short names at the base width and fits a 20-character name", () => {
    expect(smallNodeWidth("db", ADDON_NODE_CHROME)).toBe(220);
    const w = smallNodeWidth("clickhouse-analytics", ADDON_NODE_CHROME);
    // name text (~7.6px/char) plus the card chrome must fit.
    expect(w).toBeGreaterThanOrEqual(ADDON_NODE_CHROME + 20 * 7.6);
    expect(smallNodeWidth("x".repeat(80), ADDON_NODE_CHROME)).toBe(340);
  });
});

describe("addonNodeWidth", () => {
  it("widens for the CVE chip on the status row", () => {
    const row = "Live · ClickHouse";
    expect(addonNodeWidth("clickhouse", row, true)).toBeGreaterThan(addonNodeWidth("clickhouse", row, false));
  });
});

describe("assignPorts", () => {
  it("spreads several edges into one side over distinct slots, ordered by the other end", () => {
    // Three addons stacked on the left, one service to their right.
    const boxes = new Map(
      [box("a1", 0, 0), box("a2", 0, 200), box("a3", 0, 400), box("svc", 500, 200)].map((b) => [b.id, b]),
    );
    const ports = assignPorts(
      [
        { id: "e3", source: "a3", target: "svc" },
        { id: "e1", source: "a1", target: "svc" },
        { id: "e2", source: "a2", target: "svc" },
      ],
      boxes,
    );
    // Top addon lands highest on the service's left side; none share a slot.
    expect(ports.get("e1")?.targetHandle).toBe("left-1");
    expect(ports.get("e2")?.targetHandle).toBe("left-3");
    expect(ports.get("e3")?.targetHandle).toBe("left-5");
    // Each addon has one edge, so it leaves from its side's middle.
    expect(ports.get("e1")?.sourceHandle).toBe("right-3");
    // Different target slots bend at different points.
    const steps = new Set(["e1", "e2", "e3"].map((id) => ports.get(id)?.stepPosition));
    expect(steps.size).toBe(3);
  });

  it("bundles edges fanning out of one side into a trunk that branches at one lane", () => {
    // One addon on the left feeding four stacked services on the right.
    const boxes = new Map(
      [box("db", 0, 300), box("s1", 500, 0), box("s2", 500, 200), box("s3", 500, 400), box("s4", 500, 600)].map((b) => [b.id, b]),
    );
    const ports = assignPorts(
      ["s1", "s2", "s3", "s4"].map((t) => ({ id: t, source: "db", target: t })),
      boxes,
    );
    const out = ["s1", "s2", "s3", "s4"].map((id) => ports.get(id));
    // Parallel lines 10px apart read as clutter: one trunk instead.
    expect(new Set(out.map((p) => p?.sourceHandle))).toEqual(new Set(["right-3"]));
    expect(new Set(out.map((p) => p?.stepPosition)).size).toBe(1);
    // One lane for all, halfway between db's right side and the nearest card.
    expect(new Set(out.map((p) => p?.lane))).toEqual(new Set([(200 + 500) / 2]));
  });

  it("branches a trunk before the nearest of targets at different depths", () => {
    const boxes = new Map([box("db", 0, 200), box("near", 300, 0), box("far", 360, 400)].map((b) => [b.id, b]));
    const ports = assignPorts(
      [
        { id: "a", source: "db", target: "near" },
        { id: "b", source: "db", target: "far" },
      ],
      boxes,
    );
    expect(ports.get("a")?.lane).toBe(250);
    expect(ports.get("b")?.lane).toBe(250);
  });

  it("keeps a lone edge on the middle slots with a centred bend", () => {
    const boxes = new Map([box("a", 0, 0), box("b", 500, 0)].map((b) => [b.id, b]));
    expect(assignPorts([{ id: "e", source: "a", target: "b" }], boxes).get("e")).toEqual({
      sourceHandle: "right-3",
      targetHandle: "left-3",
      stepPosition: 0.5,
    });
  });

  it("spreads n edges symmetrically", () => {
    expect(slotsFor(1)).toEqual([3]);
    expect(slotsFor(2)).toEqual([2, 4]);
    expect(slotsFor(3)).toEqual([1, 3, 5]);
    expect(new Set(slotsFor(7)).size).toBe(7);
  });
});

describe("detour", () => {
  // cache | worker | web, as the canvas lays them out.
  const worker = box("worker", 400, 100, 350, 160);
  const from = { x: 280, y: 50 };
  const to = { x: 900, y: 180 };

  it("leaves a clear path alone", () => {
    expect(detour(from, to, [], 600, 0.5)).toBeNull();
    expect(detour(from, { x: 900, y: 60 }, [worker], 600, 0.5)).toBeNull();
  });

  it("bends past the card when the source row is clear", () => {
    const pts = detour(from, to, [worker], 340, 0.5);
    expect(pts).toEqual([from, { x: 882, y: 50 }, { x: 882, y: 180 }, to]);
  });

  it("takes a lane above or below when both rows are blocked", () => {
    const pts = detour({ x: 280, y: 150 }, to, [worker], 600, 0.5);
    expect(pts).toHaveLength(6);
    const lane = pts?.[2].y ?? 150;
    expect(lane < worker.y || lane > worker.y + worker.h).toBe(true);
  });

  it("falls back to the plain path when it is walled in", () => {
    expect(detour({ x: 280, y: 150 }, to, [box("wall", 290, -5000, 600, 10000)], 600, 0.5)).toBeNull();
  });

  it("draws rounded corners between the two ends", () => {
    expect(roundedPath([{ x: 0, y: 0 }, { x: 50, y: 0 }, { x: 50, y: 50 }], 10)).toBe("M0,0L40,0Q50,0 50,10L50,50");
  });
});
