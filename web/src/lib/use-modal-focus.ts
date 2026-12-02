import { useEffect, useRef, type RefObject } from "react";
import { NESTED_SURFACE_SELECTOR } from "@/lib/escape-layer";
import { markFocus, returnFocus, type FocusPoint } from "@/lib/focus-return";

const FOCUSABLE =
  'details > summary, [href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"]), [contenteditable="true"]';

// Chrome keeps a closed <details>' content laid out (content-visibility),
// so offsetParent can't tell it's unreachable: focus() on it is a no-op
// and the trap would stop on it.
function inClosedDetails(el: HTMLElement): boolean {
  for (let p = el.parentElement; p; p = p.parentElement) {
    if (p instanceof HTMLDetailsElement && !p.open && el.closest("summary")?.parentElement !== p) return true;
  }
  return false;
}

// Open panels, innermost last: only the top one traps Tab.
const stack: RefObject<HTMLElement | null>[] = [];

function tabbable(root: HTMLElement): HTMLElement[] {
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
    (el) => el.tabIndex >= 0 && (el.offsetParent !== null || el === document.activeElement) && !inClosedDetails(el),
  );
}

// The trap covers the whole modal the panel sits in, so chrome the
// dialog draws around the panel (a resize handle) stays reachable and
// Tab never escapes through it.
function trapRoot(panel: HTMLElement): HTMLElement {
  return panel.closest<HTMLElement>('[aria-modal="true"]') ?? panel;
}

const precedes = (el: Node, ref: Node) => !!(ref.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_PRECEDING);
const follows = (el: Node, ref: Node) => !!(ref.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING);

// useFocusTrap keeps Tab / Shift+Tab inside the modal around panelRef
// while `open`. It is the one Tab trap: every hand-built dialog, drawer
// and side panel goes through it (base-ui popups bring their own).
export function useFocusTrap(open: boolean, panelRef: RefObject<HTMLElement | null>) {
  useEffect(() => {
    if (!open) return;
    stack.push(panelRef);
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Tab" || e.defaultPrevented || stack[stack.length - 1] !== panelRef) return;
      const panel = panelRef.current;
      if (!panel) return;
      const root = trapRoot(panel);
      const active = document.activeElement;
      // A popover or dialog stacked on top runs its own Tab order.
      const surface = active?.closest(NESTED_SURFACE_SELECTOR);
      if (surface && !root.contains(surface) && !surface.contains(root)) return;
      const items = tabbable(root);
      if (items.length === 0) return;
      // Let the browser move within the modal; step in only when the
      // next stop would be outside it (focus on the panel itself or a
      // non-tabbable element included).
      const leaving =
        !active ||
        !root.contains(active) ||
        !items.some((el) => (e.shiftKey ? precedes(el, active) : follows(el, active)));
      if (!leaving) return;
      e.preventDefault();
      (e.shiftKey ? items[items.length - 1] : items[0]).focus();
    };
    window.addEventListener("keydown", onKey, true);
    return () => {
      window.removeEventListener("keydown", onKey, true);
      const at = stack.lastIndexOf(panelRef);
      if (at >= 0) stack.splice(at, 1);
    };
  }, [open, panelRef]);
}

// useModalFocus moves focus into the panel when `open` flips on (to
// `initialRef` when it is mounted), traps Tab inside it, and hands focus
// back to the opener on close.
export function useModalFocus(
  open: boolean,
  panelRef: RefObject<HTMLElement | null>,
  initialRef?: RefObject<HTMLElement | null>,
) {
  const point = useRef<FocusPoint | null>(null);
  useFocusTrap(open, panelRef);

  useEffect(() => {
    if (!open) return;
    point.current = markFocus();
    const panelAtOpen = panelRef.current;
    (initialRef?.current ?? (panelAtOpen ? tabbable(panelAtOpen)[0] : undefined))?.focus();
    return () => {
      returnFocus(point.current, panelAtOpen);
      point.current = null;
    };
  }, [open, panelRef, initialRef]);
}
