// pasteLines puts pasted text with line breaks into a value, or returns null
// for a single line, which the browser pastes itself.
export function pasteLines(
  value: string,
  start: number,
  end: number,
  clipboard: string,
): { value: string; caret: number } | null {
  const text = clipboard.replace(/\r\n?/g, "\n");
  if (!text.replace(/\n+$/, "").includes("\n")) return null;
  return { value: value.slice(0, start) + text + value.slice(end), caret: start + text.length };
}
