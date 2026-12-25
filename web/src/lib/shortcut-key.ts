// shortcutKey is the letter a shortcut should match. On a Cyrillic, Greek
// or other non-Latin layout e.key is the local letter ("к"), so the Latin
// shortcuts never fire; the physical key (e.code "KeyK") stands in.
export function shortcutKey(e: Pick<KeyboardEvent, "key" | "code">): string {
  const m = /^Key([A-Z])$/.exec(e.code);
  if (!m || e.key.length !== 1 || /[\x20-\x7e]/.test(e.key)) return e.key;
  return e.key === e.key.toLowerCase() ? m[1].toLowerCase() : m[1];
}
