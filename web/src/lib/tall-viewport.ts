// Focusing a page's first field on load scrolls its title out of sight on a
// very short viewport (400% zoom, a phone on its side), so whole pages use
// autoFocus={tallViewport()} and start at the top there.
export function tallViewport(): boolean {
  return typeof window !== "undefined" && window.matchMedia("(min-height: 40rem)").matches;
}
