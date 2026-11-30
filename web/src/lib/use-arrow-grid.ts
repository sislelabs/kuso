"use client";

import { useCallback, useRef } from "react";
import { useRegisterShortcuts, type Shortcut } from "@/lib/shortcuts";

const SHORTCUTS: readonly Shortcut[] = [
  { keys: ["←", "↑", "→", "↓"], description: "Move between project cards" },
  { keys: ["Home"], description: "First card" },
  { keys: ["End"], description: "Last card" },
];

// useArrowGrid lets the arrow keys move between the cards of a grid, on
// top of Tab, which still stops on every card and control. Inside the
// returned container `[data-grid-item]` is each card's link.
// Up/Down go by on-screen position, so
// they follow the responsive column count; Home/End jump to the ends.
// Returns a callback ref: the container may mount after a loading state.
export function useArrowGrid<T extends HTMLElement>(): (node: T | null) => void {
  const cleanup = useRef<(() => void) | null>(null);

  return useCallback((root: T | null) => {
    cleanup.current?.();
    cleanup.current = null;
    if (!root) return;

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      // Only from a card's own link: arrows inside a menu or an input keep
      // their native meaning.
      if (!(e.target instanceof HTMLElement) || !e.target.matches("[data-grid-item]")) return;
      const list = Array.from(root.querySelectorAll<HTMLElement>("[data-grid-item]"));
      const i = list.indexOf(e.target);
      let next: number;
      if (e.key === "ArrowRight") next = i + 1;
      else if (e.key === "ArrowLeft") next = i - 1;
      else if (e.key === "ArrowDown") next = nearestInRow(list, i, 1);
      else if (e.key === "ArrowUp") next = nearestInRow(list, i, -1);
      else if (e.key === "Home") next = 0;
      else if (e.key === "End") next = list.length - 1;
      else return;
      e.preventDefault();
      list[next]?.focus();
    };

    root.addEventListener("keydown", onKeyDown);
    cleanup.current = () => root.removeEventListener("keydown", onKeyDown);
  }, []);
}

export function useArrowGridShortcuts() {
  useRegisterShortcuts("Project list", SHORTCUTS);
}

interface Box {
  getBoundingClientRect(): { left: number; top: number; bottom: number; width: number };
}

// The card in the next/previous visual row whose centre is closest; -1 at
// the edge of the grid.
export function nearestInRow(list: readonly Box[], from: number, dir: 1 | -1): number {
  const a = list[from].getBoundingClientRect();
  const ax = a.left + a.width / 2;
  let best = -1;
  let bestRowGap = Infinity;
  let bestDx = Infinity;
  list.forEach((el, i) => {
    const b = el.getBoundingClientRect();
    const gap = dir === 1 ? b.top - a.bottom : a.top - b.bottom;
    if (gap < -1) return;
    const dx = Math.abs(b.left + b.width / 2 - ax);
    if (gap < bestRowGap - 4 || (Math.abs(gap - bestRowGap) <= 4 && dx < bestDx)) {
      best = i;
      bestRowGap = gap;
      bestDx = dx;
    }
  });
  return best;
}
