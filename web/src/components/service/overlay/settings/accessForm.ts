import type { EnvMaintenance } from "@/features/services";
import type { KusoEnvironment } from "@/types/projects";

// Mirrors the limits in server-go/internal/projects/env_access.go.
export const MAX_MESSAGE = 280;
const MIN_PASSWORD = 8;
const MAX_PASSWORD_BYTES = 72;
const MAX_RETRY_MINUTES = 1440;

export function accessStatus(env: Pick<KusoEnvironment, "spec"> | undefined): string | undefined {
  const parts = [];
  if (env?.spec.basicAuthSecret) parts.push("password");
  if (env?.spec.maintenance?.enabled) parts.push("maintenance");
  return parts.length > 0 ? parts.join(" · ") : undefined;
}

export function usernameError(v: string): string | null {
  const t = v.trim();
  if (t === "" || /^[A-Za-z0-9._@-]{1,64}$/.test(t)) return null;
  return "Use letters, digits, and . _ @ - only.";
}

// "" is valid: the server generates one.
export function passwordError(v: string): string | null {
  if (v === "") return null;
  if ([...v].length < MIN_PASSWORD) return `Use ${MIN_PASSWORD} characters or more.`;
  if (new TextEncoder().encode(v).length > MAX_PASSWORD_BYTES) return `Use ${MAX_PASSWORD_BYTES} bytes or fewer.`;
  return null;
}

export function messageError(v: string): string | null {
  const n = [...v.trim()].length;
  return n > MAX_MESSAGE ? `${n} characters. The limit is ${MAX_MESSAGE}.` : null;
}

export function minutesError(v: string): string | null {
  const t = v.trim();
  if (t === "") return null;
  if (/^\d+$/.test(t) && Number(t) >= 1 && Number(t) <= MAX_RETRY_MINUTES) return null;
  return `Use a whole number from 1 to ${MAX_RETRY_MINUTES}.`;
}

export function maintenanceBody(enabled: boolean, message: string, minutes: string): EnvMaintenance {
  if (!enabled) return { enabled: false };
  const m = message.trim();
  const mins = minutes.trim();
  return {
    enabled: true,
    ...(m ? { message: m } : {}),
    ...(mins ? { retryAfterSeconds: Number(mins) * 60 } : {}),
  };
}
