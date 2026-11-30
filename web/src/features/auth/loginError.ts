import { ApiError } from "@/lib/api-client";

// The password was right and the account has two-factor login.
export function isCodeRequired(e: unknown): boolean {
  return e instanceof ApiError && e.code === "totp_required";
}

export function loginErrorMessage(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === "totp_invalid") return "code incorrect or already used";
    if (e.status === 401) return "invalid credentials";
    if (e.status === 429) return "too many attempts, wait a minute and try again";
    if (e.status >= 500) return `server error (${e.status}), try again shortly`;
    return e.message || `login failed (${e.status})`;
  }
  // fetch rejects with a TypeError when the server is unreachable.
  if (e instanceof TypeError) return "couldn't reach the server";
  return "login failed";
}
