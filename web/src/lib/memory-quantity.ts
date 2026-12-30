// Kubernetes reads the suffix "m" as thousandths, so "512m" of memory is
// half a byte and the pod can't start. Docker users type it for megabytes.
const MILLI_RE = /^([0-9]+(?:\.[0-9]+)?)m$/;

// memoryQuantityError names the problem with a memory amount typed with a
// milli suffix, or null for anything else.
export function memoryQuantityError(label: string, value: string): string | null {
  const m = MILLI_RE.exec(value.trim());
  if (!m) return null;
  return `${label} "${value.trim()}" means ${m[1]} thousandths of a byte. Did you mean ${m[1]}Mi?`;
}
