const MACROS: Record<string, string> = {
  "@yearly": "0 0 1 1 *",
  "@annually": "0 0 1 1 *",
  "@monthly": "0 0 1 * *",
  "@weekly": "0 0 * * 0",
  "@daily": "0 0 * * *",
  "@midnight": "0 0 * * *",
  "@hourly": "0 * * * *",
};

// expandMacro turns "@daily" into its 5 fields; anything else is unchanged.
export function expandMacro(expr: string): string {
  const s = expr.trim();
  return MACROS[s.toLowerCase()] ?? s;
}
