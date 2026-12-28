import type { VerifyCheck } from "@/types/projects";
import { fromOneLine, toOneLine } from "@/lib/one-line";

// Checks are edited one per line as PATH[=STATUS][ Ns][#TEXT]: the form the
// CLI's --verify-check takes, plus how long the page may take to answer.

function formatCheck(c: VerifyCheck): string {
  return [
    c.path,
    c.status ? `=${c.status}` : "",
    c.timeoutSeconds ? ` ${c.timeoutSeconds}s` : "",
    c.contains ? `#${toOneLine(c.contains)}` : "",
  ].join("");
}

export function formatVerifyChecks(checks: readonly VerifyCheck[]): string {
  return checks.map(formatCheck).join("\n");
}

// A line the user didn't touch keeps its stored check as it is, whatever
// fields the text form can't show.
export function parseVerifyChecks(
  text: string,
  stored: readonly VerifyCheck[] = [],
): { checks: VerifyCheck[] } | { error: string } {
  const checks: VerifyCheck[] = [];
  const left = [...stored];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line) continue;
    const at = left.findIndex((c) => formatCheck(c).trim() === line);
    if (at >= 0) {
      checks.push(...left.splice(at, 1));
      continue;
    }
    const hash = line.indexOf("#");
    let head = (hash >= 0 ? line.slice(0, hash) : line).trim();
    const contains = hash >= 0 ? fromOneLine(line.slice(hash + 1)) : "";
    const timeout = /\s+(\d+)s$/.exec(head);
    if (timeout) head = head.slice(0, timeout.index);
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
    if (timeout) {
      const seconds = Number(timeout[1]);
      if (seconds < 1 || seconds > 30) return { error: `Check "${line}": the time to answer is 1s to 30s` };
      check.timeoutSeconds = seconds;
    }
    if (contains) check.contains = contains;
    checks.push(check);
  }
  if (checks.length > 10) return { error: "At most 10 checks" };
  return { checks };
}
