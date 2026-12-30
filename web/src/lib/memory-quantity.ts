// Kubernetes reads the suffix "m" as thousandths, so "512m" of memory is
// half a byte and the pod can't start. Docker users type it for megabytes.
const MILLI_RE = /^([0-9]+(?:\.[0-9]+)?)m$/;

// memoryQuantityError names the problem with a memory amount typed with a
// milli suffix, or null for anything else.
export function memoryQuantityError(label: string, value: string | null | undefined): string | null {
  // A server that leaves the field out sends no value at all.
  const typed = (value ?? "").trim();
  const m = MILLI_RE.exec(typed);
  if (!m) return null;
  return `${label} "${typed}" means ${m[1]} thousandths of a byte. Did you mean ${m[1]}Mi?`;
}
