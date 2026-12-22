// Initial canvas layout via dagre. Computes (x, y) for each node so
// services stack on the left and addons on the right; edges flow
// left-to-right. Layout runs once on first load — drags persist to
// localStorage from then on.

import dagre from "dagre";
import type { Node, Edge } from "@xyflow/react";
import { serviceShortName } from "@/lib/utils";
import { serviceLabel } from "@/lib/env-target";
import type { KusoService } from "@/types/projects";
import {
  ADDON_NODE_CHROME,
  COMPACT_SERVICE_NODE_HEIGHT,
  COMPACT_SERVICE_NODE_WIDTH,
  CRON_NODE_CHROME,
  SERVICE_NODE_MIN_HEIGHT,
  serviceNodeWidth,
  smallNodeWidth,
} from "./geometry";

const NODE_WIDTH = 280;
const NODE_HEIGHT = 140;

const compactNode = (n: Node) => n.type === "service" && (n.data as { compact?: unknown }).compact === true;

// Rendered heights by node id. A service card grows by a line for its
// badges, a domain warning, a failed build and a failure's cause.
export type NodeHeights = Readonly<Record<string, number>>;

function heightOf(n: Node, measured: NodeHeights): number {
  return compactNode(n) ? COMPACT_SERVICE_NODE_HEIGHT : Math.max(NODE_HEIGHT, measured[n.id] ?? 0);
}

// Cards widen for long names; lay them out at the width they render.
function widthOf(n: Node): number {
  const nameOf = (v: unknown) => (typeof v === "string" ? v : "");
  if (n.type === "addon") {
    const d = n.data as { project?: unknown; addon?: { metadata?: { name?: unknown } } };
    return smallNodeWidth(serviceShortName(nameOf(d.project), nameOf(d.addon?.metadata?.name)), ADDON_NODE_CHROME);
  }
  if (n.type === "cron") {
    const d = n.data as { project?: unknown; cron?: { metadata?: { name?: unknown }; spec?: { displayName?: unknown } } };
    const name = nameOf(d.cron?.spec?.displayName).trim() || serviceShortName(nameOf(d.project), nameOf(d.cron?.metadata?.name));
    return smallNodeWidth(name, CRON_NODE_CHROME);
  }
  if (n.type !== "service") return NODE_WIDTH;
  if (compactNode(n)) return COMPACT_SERVICE_NODE_WIDTH;
  const d = n.data as { project?: unknown; service?: KusoService };
  if (!d.service || typeof d.service.metadata?.name !== "string") return serviceNodeWidth("");
  return serviceNodeWidth(serviceLabel(typeof d.project === "string" ? d.project : "", d.service));
}

export function autoLayout(nodes: Node[], edges: Edge[], measured: NodeHeights = {}): Node[] {
  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: "LR", nodesep: 32, ranksep: 96 });
  g.setDefaultEdgeLabel(() => ({}));

  // dagre orders nodes within a rank by insertion order, and the API
  // returns services/addons in no fixed order: sort so a first load
  // without a stored layout lands the same way every time.
  const byId = (a: { id: string }, b: { id: string }) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  [...nodes].sort(byId).forEach((n) => {
    g.setNode(n.id, { width: widthOf(n), height: heightOf(n, measured) });
  });
  [...edges].sort(byId).forEach((e) => {
    g.setEdge(e.source, e.target);
  });

  dagre.layout(g);

  return nodes.map((n) => {
    const pos = g.node(n.id);
    return {
      ...n,
      position: {
        x: pos.x - widthOf(n) / 2,
        y: pos.y - heightOf(n, measured) / 2,
      },
    };
  });
}

const STORAGE_KEY = (project: string) => `kuso.canvas.layout.${project}`;

export type StoredLayout = Record<string, { x: number; y: number }>;

export function loadStoredLayout(project: string): StoredLayout {
  if (typeof window === "undefined") return {};
  try {
    const raw = localStorage.getItem(STORAGE_KEY(project));
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object") return {};
    const out: StoredLayout = {};
    for (const [id, pos] of Object.entries(parsed as Record<string, unknown>)) {
      const p = pos as { x?: unknown; y?: unknown } | null;
      if (p && typeof p.x === "number" && typeof p.y === "number" && Number.isFinite(p.x) && Number.isFinite(p.y)) {
        out[id] = { x: p.x, y: p.y };
      }
    }
    return out;
  } catch {
    return {};
  }
}

export function saveStoredLayout(project: string, layout: StoredLayout) {
  if (typeof window === "undefined") return;
  try {
    localStorage.setItem(STORAGE_KEY(project), JSON.stringify(layout));
  } catch {
    // localStorage might be full or disabled; skip silently
  }
}

export function clearStoredLayout(project: string) {
  if (typeof window === "undefined") return;
  try {
    localStorage.removeItem(STORAGE_KEY(project));
  } catch {
    // storage disabled; nothing to clear
  }
}

export function applyStoredLayout(nodes: Node[], stored: StoredLayout): Node[] {
  return nodes.map((n) => {
    if (stored[n.id]) {
      return { ...n, position: stored[n.id] };
    }
    return n;
  });
}

const MIN_CARD_GAP = 16;

// makeRoomForGrownCards moves a card down when the one above it grew over
// it. Cards the user placed on top of each other stay as they are.
export function makeRoomForGrownCards(nodes: Node[], measured: NodeHeights): Node[] {
  const base = (n: Node) => (n.type === "service" && !compactNode(n) ? SERVICE_NODE_MIN_HEIGHT : COMPACT_SERVICE_NODE_HEIGHT);
  const real = (n: Node) => (compactNode(n) ? COMPACT_SERVICE_NODE_HEIGHT : Math.max(base(n), measured[n.id] ?? 0));
  const y = new Map(nodes.map((n) => [n.id, n.position.y]));
  const byY = [...nodes].sort((a, b) => a.position.y - b.position.y);
  byY.forEach((low, i) => {
    for (const high of byY.slice(0, i)) {
      const sameColumn = high.position.x < low.position.x + widthOf(low) && low.position.x < high.position.x + widthOf(high);
      if (!sameColumn || high.position.y + base(high) > low.position.y) continue;
      const bottom = y.get(high.id)! + real(high);
      if (bottom > y.get(low.id)!) y.set(low.id, bottom + MIN_CARD_GAP);
    }
  });
  return nodes.map((n) => (y.get(n.id) === n.position.y ? n : { ...n, position: { ...n.position, y: y.get(n.id)! } }));
}
