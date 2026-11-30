import { ApiError } from "@/lib/api-client";

// The password was right and the account has two-factor login.
export function isCodeRequired(e: unknown): boolean {
  return e instanceof ApiError && e.code === "totp_required";
}

// The username and password together were refused, so both fields are wrong.
export function isBadCredentials(e: unknown): boolean {
  return e instanceof ApiError && e.status === 401 && e.code !== "totp_invalid" && e.code !== "totp_required";
}

export function loginErrorMessage(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.code === "totp_invalid") return "That code is incorrect or was already used.";
    if (e.status === 401) return "Wrong username or password.";
    if (e.status === 429) return "Too many attempts. Wait a minute and try again.";
    if (e.status >= 500) return `Server error (${e.status}). Try again shortly.`;
    return e.message || `Sign-in failed (${e.status}).`;
  }
  // fetch rejects with a TypeError when the server is unreachable.
  if (e instanceof TypeError) return "Couldn't reach the server.";
  return "Sign-in failed.";
}
