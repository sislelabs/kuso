import type { VerifyCheck } from "@/types/projects";

// Checks are edited one per line as PATH[=STATUS][#TEXT], the form the CLI's
// --verify-check takes.

export function formatVerifyChecks(checks: readonly VerifyCheck[]): string {
  return checks
    .map((c) => `${c.path}${c.status ? `=${c.status}` : ""}${c.contains ? `#${c.contains}` : ""}`)
    .join("\n");
}

export function parseVerifyChecks(text: string): { checks: VerifyCheck[] } | { error: string } {
  const checks: VerifyCheck[] = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const hash = line.indexOf("#");
    const head = hash >= 0 ? line.slice(0, hash) : line;
    const contains = hash >= 0 ? line.slice(hash + 1) : "";
    const eq = head.indexOf("=");
    const path = (eq >= 0 ? head.slice(0, eq) : head).trim();
    if (!path.startsWith("/") || path.startsWith("//") || /\s/.test(path)) {
      return { error: `Check "${line}": start with a path like /checkout` };
    }
    const check: VerifyCheck = { path };
    if (eq >= 0) {
      const status = Number(head.slice(eq + 1).trim());
      if (!Number.isInteger(status) || status < 100 || status > 599) {
        return { error: `Check "${line}": ${head.slice(eq + 1).trim()} is not an HTTP status` };
      }
      check.status = status;
    }
    if (contains) check.contains = contains;
    checks.push(check);
  }
  if (checks.length > 10) return { error: "At most 10 checks" };
  return { checks };
}
