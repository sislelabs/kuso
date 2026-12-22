// Pure geometry for the canvas: which node an arrow key moves to, the
// reading order Tab/j/k follow, and which sides an edge leaves/enters.

export interface Box {
  id: string;
  x: number;
  y: number;
  w: number;
  h: number;
}

export type Direction = "up" | "down" | "left" | "right";
export type Side = "top" | "right" | "bottom" | "left";

const center = (b: Box) => ({ cx: b.x + b.w / 2, cy: b.y + b.h / 2 });

// readingOrder sorts boxes top-to-bottom, then left-to-right. Boxes whose
// centres sit within half a row of each other count as the same row, so
// a few pixels of drag jitter doesn't reorder a visually aligned row.
export function readingOrder(boxes: readonly Box[]): Box[] {
  const rowTolerance = 40;
  return [...boxes].sort((a, b) => {
    const ca = center(a);
    const cb = center(b);
    if (Math.abs(ca.cy - cb.cy) > rowTolerance) return ca.cy - cb.cy;
    return ca.cx - cb.cx || (a.id < b.id ? -1 : 1);
  });
}

// nextInDirection picks the nearest box whose centre lies in the pressed
// direction, preferring boxes straight ahead over ones off to the side
// (sideways distance costs triple). Returns null at the edge of the graph.
export function nextInDirection(boxes: readonly Box[], fromId: string, dir: Direction): string | null {
  const from = boxes.find((b) => b.id === fromId);
  if (!from) return null;
  const { cx, cy } = center(from);
  let best: { id: string; score: number } | null = null;
  for (const b of boxes) {
    if (b.id === fromId) continue;
    const c = center(b);
    const dx = c.cx - cx;
    const dy = c.cy - cy;
    const ahead = dir === "right" ? dx : dir === "left" ? -dx : dir === "down" ? dy : -dy;
    const side = dir === "left" || dir === "right" ? Math.abs(dy) : Math.abs(dx);
    // Must be ahead, and more ahead than sideways-ish (a 63° cone).
    if (ahead <= 1 || side > ahead * 2) continue;
    const score = ahead + side * 3;
    if (!best || score < best.score) best = { id: b.id, score };
  }
  return best?.id ?? null;
}

// facingSides returns the side of each box that faces the other, so an
// edge leaves and enters on the short way round. Horizontal sides win
// unless the boxes are clearly stacked, which keeps the left-to-right
// layout's edges horizontal.
export function facingSides(source: Box, target: Box): { source: Side; target: Side } {
  const s = center(source);
  const t = center(target);
  const dx = t.cx - s.cx;
  const dy = t.cy - s.cy;
  // Stacked: boxes overlap horizontally, so a side-to-side edge would
  // have to loop around.
  const overlapX = Math.min(source.x + source.w, target.x + target.w) - Math.max(source.x, target.x);
  if (overlapX > 0 && Math.abs(dy) > Math.abs(dx) * 0.5) {
    return dy >= 0 ? { source: "bottom", target: "top" } : { source: "top", target: "bottom" };
  }
  return dx >= 0 ? { source: "right", target: "left" } : { source: "left", target: "right" };
}

// Each side of a node carries PORT_SLOTS anchor points, evenly spaced, so
// edges meeting one side spread out instead of stacking on its midpoint.
export const PORT_SLOTS = 7;

// slotFraction is where slot i sits along its side (0 = top/left end).
export function slotFraction(i: number): number {
  return (i + 1) / (PORT_SLOTS + 1);
}

// slotsFor spreads n edges over the side's slots, centred: one edge takes
// the middle slot, two sit either side of it, and so on. Past
// PORT_SLOTS edges the slots are shared.
export function slotsFor(n: number): number[] {
  return Array.from({ length: n }, (_, i) =>
    Math.min(PORT_SLOTS - 1, Math.max(0, Math.round(((i + 1) * (PORT_SLOTS + 1)) / (n + 1)) - 1)),
  );
}

export interface EdgePorts {
  sourceHandle: string;
  targetHandle: string;
  // Where the bend sits between the two ends (smoothstep stepPosition):
  // edges into different ports bend at different points, so parallel
  // edges between two columns don't share one vertical lane.
  stepPosition: number;
  // A trunk's branching lane (x for left/right sides, y for top/bottom),
  // shared by every edge in the trunk.
  lane?: number;
}

// assignPorts picks, for every edge, the facing sides of its two nodes
// and a distinct slot on each. Edges sharing a node side are ordered by
// where their other end sits along that side, so they fan out without
// crossing each other at the node.
export function assignPorts(
  edges: readonly { id: string; source: string; target: string }[],
  boxById: ReadonlyMap<string, Box>,
): Map<string, EdgePorts> {
  // `own`/`facing`: the coordinate of this end's side and of the other
  // box's facing side, across the gap between them.
  type End = { edge: string; end: "source" | "target"; key: string; side: Side; other: number; own: number; facing: number };
  const ends: End[] = [];
  for (const e of edges) {
    const s = boxById.get(e.source);
    const t = boxById.get(e.target);
    if (!s || !t) continue;
    const sides = facingSides(s, t);
    const along = (b: Box, side: Side) => {
      const c = center(b);
      return side === "left" || side === "right" ? c.cy : c.cx;
    };
    const edgeAt = (b: Box, side: Side) =>
      side === "left" ? b.x : side === "right" ? b.x + b.w : side === "top" ? b.y : b.y + b.h;
    ends.push({ edge: e.id, end: "source", key: `${e.source}|${sides.source}`, side: sides.source, other: along(t, sides.source), own: edgeAt(s, sides.source), facing: edgeAt(t, sides.target) });
    ends.push({ edge: e.id, end: "target", key: `${e.target}|${sides.target}`, side: sides.target, other: along(s, sides.target), own: edgeAt(t, sides.target), facing: edgeAt(s, sides.source) });
  }
  const groups = new Map<string, End[]>();
  for (const end of ends) {
    const g = groups.get(end.key);
    if (g) g.push(end);
    else groups.set(end.key, [end]);
  }
  const slot = new Map<string, { side: Side; slot: number }>();
  const mid = (PORT_SLOTS - 1) / 2;
  // Edges fanning out of one side leave as a single trunk from its middle
  // and branch at one lane; spread over the slots they ran as parallel
  // lines a few pixels apart.
  const trunk = new Map<string, number>();
  for (const g of groups.values()) {
    if (g[0].end === "source" && g.length > 1) {
      // Branch halfway to the nearest target, so no branch cuts a card.
      const forward = g[0].side === "right" || g[0].side === "bottom";
      const nearest = forward ? Math.min(...g.map((x) => x.facing)) : Math.max(...g.map((x) => x.facing));
      const lane = (g[0].own + nearest) / 2;
      for (const end of g) {
        slot.set(`${end.edge}|source`, { side: end.side, slot: mid });
        trunk.set(end.edge, lane);
      }
      continue;
    }
    g.sort((a, b) => a.other - b.other || (a.edge < b.edge ? -1 : 1));
    const slots = slotsFor(g.length);
    g.forEach((end, i) => slot.set(`${end.edge}|${end.end}`, { side: end.side, slot: slots[i] }));
  }
  const out = new Map<string, EdgePorts>();
  for (const e of edges) {
    const s = slot.get(`${e.id}|source`);
    const t = slot.get(`${e.id}|target`);
    if (!s || !t) continue;
    const lane = trunk.get(e.id);
    out.set(e.id, {
      sourceHandle: portId(s.side, s.slot),
      targetHandle: portId(t.side, t.slot),
      stepPosition: lane === undefined ? 0.5 + ((t.slot - mid) / mid) * 0.25 : 0.5,
      ...(lane === undefined ? {} : { lane }),
    });
  }
  return out;
}

export function portId(side: Side, slot: number): string {
  return `${side}-${slot}`;
}

// serviceNodeWidth sizes a service card to its name: 280px base, growing
// for longer names up to 380px, past which the name truncates (with a
// tooltip). The estimate is ~7.6px per character of 14px medium text
// plus the icon, padding and the actions button.
export const SERVICE_NODE_MIN_WIDTH = 280;
// Compact density: one size for every service card (3 grid units tall,
// like an addon).
// min-h-[120px] on the full card.
export const SERVICE_NODE_MIN_HEIGHT = 120;
export const COMPACT_SERVICE_NODE_WIDTH = 240;
export const COMPACT_SERVICE_NODE_HEIGHT = 72;
export const SERVICE_NODE_MAX_WIDTH = 380;
export function serviceNodeWidth(name: string): number {
  const est = Math.round(76 + name.length * 7.6);
  return Math.min(SERVICE_NODE_MAX_WIDTH, Math.max(SERVICE_NODE_MIN_WIDTH, est));
}

// Addon and cron cards start at 220px and widen the same way, so a name
// up to ~20 characters shows in full. `chrome` is the card's fixed
// horizontal cost (padding, icon, actions button).
export const SMALL_NODE_MIN_WIDTH = 220;
export const SMALL_NODE_MAX_WIDTH = 340;
export const ADDON_NODE_CHROME = 82;
export const CRON_NODE_CHROME = 72;
export function smallNodeWidth(name: string, chrome: number): number {
  const est = Math.round(chrome + name.length * 7.6);
  return Math.min(SMALL_NODE_MAX_WIDTH, Math.max(SMALL_NODE_MIN_WIDTH, est));
}

// addonNodeWidth also leaves room for the status row ("Live · ClickHouse
// · 10Gi") and, when shown, the CVE chip that rides at its end.
export function addonNodeWidth(name: string, statusRow: string, cveChip: boolean): number {
  const row = Math.round(ADDON_NODE_CHROME - 8 + statusRow.length * 7 + (cveChip ? 84 : 0));
  return Math.min(SMALL_NODE_MAX_WIDTH, Math.max(smallNodeWidth(name, ADDON_NODE_CHROME), row));
}

export interface Pt {
  x: number;
  y: number;
}

// Clear space kept between a detour and the cards it goes round.
const LANE_GAP = 18;

function crosses(a: Pt, b: Pt, box: Box): boolean {
  const pad = 4;
  return (
    Math.max(a.x, b.x) > box.x - pad &&
    Math.min(a.x, b.x) < box.x + box.w + pad &&
    Math.max(a.y, b.y) > box.y - pad &&
    Math.min(a.y, b.y) < box.y + box.h + pad
  );
}

const blocked = (pts: readonly Pt[], boxes: readonly Box[]) =>
  pts.some((p, i) => i > 0 && boxes.some((b) => crosses(pts[i - 1], p, b)));

// detour routes a left-to-right edge round the cards between its two ends:
// an edge that ran behind one would come out the other side reading as that
// card's own connection. Null when the plain path is already clear, or when
// no simple way round exists. `spread` (0..1) keeps parallel detours apart.
export function detour(from: Pt, to: Pt, boxes: readonly Box[], plainX: number, spread: number): Pt[] | null {
  if (to.x - from.x < LANE_GAP * 2) return null;
  const bend = (x: number): Pt[] => [from, { x, y: from.y }, { x, y: to.y }, to];
  if (!blocked(bend(plainX), boxes)) return null;
  const jitter = (spread - 0.5) * LANE_GAP;
  const near = from.x + LANE_GAP + jitter / 2;
  const far = to.x - LANE_GAP - jitter / 2;
  for (const x of [far, near]) {
    const pts = bend(x);
    if (!blocked(pts, boxes)) return pts;
  }
  const mid = (from.y + to.y) / 2;
  const lanes = boxes
    .filter((b) => b.x < to.x && b.x + b.w > from.x)
    .flatMap((b) => [b.y - LANE_GAP + jitter / 2, b.y + b.h + LANE_GAP + jitter / 2])
    .sort((a, b) => Math.abs(a - mid) - Math.abs(b - mid));
  for (const y of lanes) {
    const pts = [from, { x: near, y: from.y }, { x: near, y }, { x: far, y }, { x: far, y: to.y }, to];
    if (!blocked(pts, boxes)) return pts;
  }
  return null;
}

// roundedPath draws an orthogonal polyline with rounded corners.
export function roundedPath(pts: readonly Pt[], radius: number): string {
  let d = `M${pts[0].x},${pts[0].y}`;
  for (let i = 1; i < pts.length - 1; i++) {
    const [a, c, b] = [pts[i - 1], pts[i], pts[i + 1]];
    const la = Math.hypot(c.x - a.x, c.y - a.y);
    const lb = Math.hypot(b.x - c.x, b.y - c.y);
    const r = Math.min(radius, la / 2, lb / 2);
    if (r < 0.5) {
      d += `L${c.x},${c.y}`;
      continue;
    }
    const p = { x: c.x + ((a.x - c.x) / la) * r, y: c.y + ((a.y - c.y) / la) * r };
    const q = { x: c.x + ((b.x - c.x) / lb) * r, y: c.y + ((b.y - c.y) / lb) * r };
    d += `L${p.x},${p.y}Q${c.x},${c.y} ${q.x},${q.y}`;
  }
  const end = pts[pts.length - 1];
  return `${d}L${end.x},${end.y}`;
}
