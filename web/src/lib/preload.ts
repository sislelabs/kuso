// preloadOnIdle warms lazily loaded chunks once the page has settled, so a
// later click doesn't wait for the network. Skipped when the user asked for
// less data. Returns a cancel function.
export function preloadOnIdle(imports: readonly (() => Promise<unknown>)[]): () => void {
  if (typeof window === "undefined" || saveData()) return () => {};
  let cancelled = false;
  const run = () => {
    if (cancelled) return;
    for (const load of imports) void load().catch(() => {});
  };
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(run, { timeout: 5000 });
    return () => {
      cancelled = true;
      window.cancelIdleCallback(id);
    };
  }
  const id = window.setTimeout(run, 2500);
  return () => {
    cancelled = true;
    window.clearTimeout(id);
  };
}

function saveData(): boolean {
  const c: unknown = "connection" in navigator ? navigator.connection : null;
  return typeof c === "object" && c !== null && "saveData" in c && c.saveData === true;
}
