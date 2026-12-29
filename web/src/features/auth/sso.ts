import { safeRedirectTarget } from "./redirect";

// ssoStartPath is where a provider button on /login leads. It passes on the
// page the user was going to; the server checks it again before using it.
export function ssoStartPath(provider: "github" | "oauth2", loginUrl: string): string {
  const url = new URL(loginUrl);
  const next = safeRedirectTarget(url.searchParams.get("next"), url.origin);
  const start = `/api/auth/${provider}`;
  return next ? `${start}?next=${encodeURIComponent(next)}` : start;
}

const SSO_ERRORS: Record<string, string> = {
  denied: "The sign-in was cancelled at the provider.",
  expired: "That sign-in expired or was already used. Try again.",
  disabled: "This account is disabled. Ask an admin to enable it.",
  conflict:
    "An account with this username or email already exists and isn't linked to this sign-in. Sign in with its password, or ask an admin.",
  no_email:
    'The provider didn\'t share a verified email address, so no account was created. On GitHub, verify one under Settings > Emails, then try again. If you have one, ask an admin to check that the GitHub App has the account permission "Email addresses: Read-only".',
  no_id:
    'The provider sent no stable user id, so kuso can\'t tell accounts apart. An admin has to point OAUTH2_CLIENT_USER_INFO_URL at an endpoint that returns "sub" or "id".',
};

// ssoErrorMessage words the ?error= the server puts on /login after a failed
// provider sign-in (oauth.go, loginErr*), or null when there is none.
export function ssoErrorMessage(search: string): string | null {
  const reason = new URLSearchParams(search).get("error");
  if (!reason) return null;
  return Object.hasOwn(SSO_ERRORS, reason)
    ? SSO_ERRORS[reason]
    : "The provider sign-in didn't work. Try again, or ask an admin to check the server log.";
}
