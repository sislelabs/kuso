// Where focus goes when a dialog closes. The opener is often gone by then
// (a menu item in a closed popover, a button its own dialog replaced), so a
// short trail of what had focus before it stands in.
const TRAIL = 8;
let trail: HTMLElement[] = [];

function remember(el: EventTarget | null) {
  if (!(el instanceof HTMLElement) || el === document.body) return;
  trail = [el, ...trail.filter((x) => x !== el && x.isConnected)].slice(0, TRAIL);
}

if (typeof document !== "undefined") {
  document.addEventListener("focusin", (e) => remember(e.target));
}

function visible(el: HTMLElement): boolean {
  return el.isConnected && el.getClientRects().length > 0 && !el.closest("[inert]");
}

export type FocusPoint = readonly HTMLElement[];

// Call when a dialog opens, before focus moves into it.
export function markFocus(): FocusPoint {
  remember(document.activeElement);
  return trail;
}

// focusIsLoose: nothing outside the closing panel has deliberately taken
// focus. An exit animation keeps the panel mounted with focus still inside.
export function focusIsLoose(
  active: Pick<Node, "isConnected"> | null,
  body: unknown,
  panel: { contains(other: unknown): boolean } | null,
): boolean {
  return !active || active === body || !active.isConnected || !!panel?.contains(active);
}

export function returnFocus(point: FocusPoint | null, panel: HTMLElement | null): void {
  const inPanel = panel ? { contains: (n: unknown) => n instanceof Node && panel.contains(n) } : null;
  if (!point || !focusIsLoose(document.activeElement, document.body, inPanel)) return;
  for (const el of point) {
    if (panel?.contains(el) || !visible(el)) continue;
    el.focus({ preventScroll: true });
    if (document.activeElement === el) return;
  }
  document.getElementById("main")?.focus({ preventScroll: true });
}
