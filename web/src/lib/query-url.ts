// setQueryURL changes the query of the current page without a router
// navigation, which fetches the route again and, when the server can't be
// reached, falls back to a full page load that loses everything on screen.
// Next's useSearchParams follows native history calls.
export function setQueryURL(url: string, mode: "push" | "replace" = "replace") {
  if (mode === "push") window.history.pushState(null, "", url);
  else window.history.replaceState(null, "", url);
}
