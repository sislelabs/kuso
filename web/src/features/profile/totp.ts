import { api } from "@/lib/api-client";

export interface TOTPStatus {
  enabled: boolean;
  recoveryCodes: number;
  // False for accounts that only sign in through GitHub or OAuth2.
  hasPassword: boolean;
}

export interface TOTPEnrollment {
  secret: string;
  uri: string;
}

export interface RecoveryCodes {
  recoveryCodes: string[];
}

export async function getTOTPStatus(): Promise<TOTPStatus> {
  return api("/api/users/profile/totp");
}

export async function enrollTOTP(password: string): Promise<TOTPEnrollment> {
  return api("/api/users/profile/totp/enroll", { method: "POST", body: { password } });
}

export async function confirmTOTP(code: string): Promise<RecoveryCodes> {
  return api("/api/users/profile/totp/confirm", { method: "POST", body: { code } });
}

export async function replaceRecoveryCodes(code: string): Promise<RecoveryCodes> {
  return api("/api/users/profile/totp/recovery-codes", { method: "POST", body: { code } });
}

export async function disableTOTP(password: string, code: string): Promise<void> {
  return api("/api/users/profile/totp/disable", { method: "POST", body: { password, code } });
}

// Admin removal of another user's second factor.
export async function resetUserTOTP(userId: string): Promise<void> {
  return api(`/api/users/id/${encodeURIComponent(userId)}/totp`, { method: "DELETE" });
}

// The secret in groups of four, the way authenticator apps show it.
export function groupSecret(secret: string): string {
  return secret.replace(/(.{4})(?=.)/g, "$1 ");
}
