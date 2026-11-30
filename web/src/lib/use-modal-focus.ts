import { useEffect, useRef, type RefObject } from "react";
import { NESTED_SURFACE_SELECTOR } from "@/lib/escape-layer";
import { markFocus, returnFocus, type FocusPoint } from "@/lib/focus-return";

const FOCUSABLE =
  'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

// Open panels, innermost last: only the top one traps Tab.
const stack: RefObject<HTMLElement | null>[] = [];

// useModalFocus moves focus into the panel when `open` flips on (to
// `initialRef` when it is mounted), keeps Tab / Shift+Tab inside it, and
// hands focus back to the opener on close.
export function useModalFocus(
  open: boolean,
  panelRef: RefObject<HTMLElement | null>,
  initialRef?: RefObject<HTMLElement | null>,
) {
  const point = useRef<FocusPoint | null>(null);

  useEffect(() => {
    if (!open) return;
    point.current = markFocus();
    stack.push(panelRef);
    const panelAtOpen = panelRef.current;
    const tabbable = (panel: HTMLElement) =>
      Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
        (el) => el.tabIndex >= 0 && (el.offsetParent !== null || el === document.activeElement),
      );
    (initialRef?.current ?? (panelAtOpen ? tabbable(panelAtOpen)[0] : undefined))?.focus();

    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Tab" || stack[stack.length - 1] !== panelRef) return;
      const panel = panelRef.current;
      if (!panel) return;
      const active = document.activeElement;
      // A popover or dialog stacked on top runs its own Tab order.
      const surface = active?.closest(NESTED_SURFACE_SELECTOR);
      if (surface && !panel.contains(surface) && !surface.contains(panel)) return;
      const items = tabbable(panel);
      if (items.length === 0) return;
      const first = items[0];
      const last = items[items.length - 1];
      if (e.shiftKey ? active === first || !panel.contains(active) : active === last || !panel.contains(active)) {
        e.preventDefault();
        (e.shiftKey ? last : first).focus();
      }
    };
    window.addEventListener("keydown", onKey, true);
    return () => {
      window.removeEventListener("keydown", onKey, true);
      const at = stack.lastIndexOf(panelRef);
      if (at >= 0) stack.splice(at, 1);
      returnFocus(point.current, panelAtOpen);
      point.current = null;
    };
  }, [open, panelRef, initialRef]);
}
