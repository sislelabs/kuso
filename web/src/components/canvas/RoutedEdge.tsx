"use client";

import { BaseEdge, Position, getSmoothStepPath, type Edge, type EdgeProps } from "@xyflow/react";
import { detour, roundedPath, type Box } from "./geometry";

export interface RoutedEdgeData extends Record<string, unknown> {
  stepPosition?: number;
  lane?: number;
  // Every card on the canvas; the edge's own two ends are skipped.
  boxes?: readonly Box[];
}

const RADIUS = 18;

// RoutedEdge is React Flow's smoothstep edge, except that it goes round a
// card in its way instead of passing behind it.
export function RoutedEdge(p: EdgeProps<Edge<RoutedEdgeData>>) {
  const step = p.data?.stepPosition ?? 0.5;
  const lane = p.data?.lane;
  const sideways = p.sourcePosition === Position.Right && p.targetPosition === Position.Left;
  const horizontal = p.sourcePosition === Position.Left || p.sourcePosition === Position.Right;
  const [plain] = getSmoothStepPath({
    ...p,
    borderRadius: RADIUS,
    offset: 24,
    stepPosition: step,
    ...(lane === undefined ? {} : horizontal ? { centerX: lane } : { centerY: lane }),
  });
  const around = sideways
    ? detour(
        { x: p.sourceX, y: p.sourceY },
        { x: p.targetX, y: p.targetY },
        (p.data?.boxes ?? []).filter((b) => b.id !== p.source && b.id !== p.target),
        lane ?? p.sourceX + 24 + (p.targetX - p.sourceX - 48) * step,
        step,
      )
    : null;
  return <BaseEdge id={p.id} path={around ? roundedPath(around, RADIUS) : plain} style={p.style} />;
}
