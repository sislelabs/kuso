// Text areas edit one entry per line, so a value with line breaks is shown
// as a JSON string: KEY="first\nsecond".

export function toOneLine(value: string): string {
  return /[\r\n]/.test(value) ? JSON.stringify(value) : value;
}

export function fromOneLine(text: string): string {
  if (!text.startsWith('"')) return text;
  try {
    const v: unknown = JSON.parse(text);
    return typeof v === "string" ? v : text;
  } catch {
    return text;
  }
}
