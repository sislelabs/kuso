import { ApiError, canPropose, proposeChange } from "./api-client";
import { toast } from "./toast";
import { ChangeRequested } from "./requestMode";

const PRODUCTION_ADMIN_REQUIRED = "production_admin_required";
const MAX_MESSAGE = 400;

const NETWORK = "Couldn't reach the kuso server. Check your connection and try again.";

// Bare status words the server emits when it has nothing better to say
// ("unauthorized", "internal"). They add nothing over our own sentence.
const BARE = new Set([
  "unauthorized",
  "forbidden",
  "not found",
  "conflict",
  "bad request",
  "internal",
  "internal error",
  "internal server error",
  "service unavailable",
  "bad gateway",
  "gateway timeout",
  "too many requests",
  "request entity too large",
  "unprocessable entity",
]);

// Fragments that mark a message as plumbing (Go/kube/transport internals)
// rather than something a person can act on.
const TECHNICAL = [
  /^\d{3}\b/, // "500 Internal Server Error" — the statusText fallback
  /<\/?[a-z][\s\S]*>/i, // an HTML error page from a proxy
  /\b(json|yaml): /i,
  /unexpected end of json/i,
  /cannot unmarshal/i,
  /invalid character/i,
  /context deadline exceeded/i,
  /context canceled/i,
  /\bdial tcp\b/i,
  /connection (refused|reset)/i,
  /\bEOF\b/,
  /rpc error/i,
  /\bpanic\b/i,
  /goroutine \d+/i,
  /\bsql: /i,
  /\bpq: /i,
  /SQLSTATE/i,
  /\bnil pointer\b/i,
];

// isHumanMessage decides whether the server's own message is worth
// showing verbatim. Conflict and validation messages usually are
// ("addon demo/db already exists"); transport and decode errors aren't.
// Length alone doesn't disqualify one: the longest are often the ones that
// say what to do instead, so describeError clips them.
export function isHumanMessage(msg: string): boolean {
  const m = msg.trim();
  if (m === "" || m.length > MAX_MESSAGE * 5) return false;
  if (BARE.has(m.toLowerCase().replace(/[.!]+$/, ""))) return false;
  return !TECHNICAL.some((re) => re.test(m));
}

// The sentinel chain the server wraps a reason in ("projects: invalid: ",
// "patch service: addons: conflict: ") says nothing the reason doesn't.
const WRAP = /^(?:[a-z][\w /.-]{0,40}: ){0,4}?(?:invalid|conflict|not found|forbidden|bad request): (?=\S)/;

export function stripWrap(msg: string): string {
  let m = msg.trim();
  for (let prev = ""; prev !== m; ) {
    prev = m;
    m = m.replace(WRAP, "");
  }
  return m;
}

// clip shortens a long message to the first sentences that fit.
function clip(msg: string): string {
  if (msg.length <= MAX_MESSAGE) return msg;
  const head = msg.slice(0, MAX_MESSAGE);
  const end = Math.max(head.lastIndexOf(". "), head.lastIndexOf("; "));
  return `${(end > MAX_MESSAGE / 3 ? head.slice(0, end) : head.replace(/\s+\S*$/, "")).trimEnd()}…`;
}

function sentence(msg: string): string {
  const m = msg.trim();
  const capped = m.charAt(0).toUpperCase() + m.slice(1);
  return /[.!?…]$/.test(capped) ? capped : `${capped}.`;
}

function isNetworkError(e: unknown): boolean {
  // fetch() rejects with a TypeError ("Failed to fetch", "Load failed",
  // "NetworkError when attempting to fetch resource") when the server is
  // unreachable; that's the only TypeError api() can surface.
  return e instanceof TypeError;
}

function isAbort(e: unknown): boolean {
  return e instanceof Error && (e.name === "AbortError" || e.name === "TimeoutError");
}

function forStatus(status: number): string | null {
  if (status === 401) return "Your session has expired. Sign in again to continue.";
  if (status === 403) return "You don't have permission to do that. Ask an admin to grant your role access.";
  if (status === 404) return "That no longer exists. It may have been deleted or renamed; refresh and try again.";
  if (status === 409) return "Someone else changed this at the same time. Refresh to get the latest version and try again.";
  if (status === 413) return "That's too large for the server to accept. Try a smaller file or fewer items.";
  if (status === 422 || status === 400) return "Some of the values weren't accepted. Check them and try again.";
  if (status === 429) return "Too many requests in a short time. Wait a few seconds and try again.";
  if (status === 502 || status === 503 || status === 504)
    return "The kuso server isn't responding right now. It may be restarting; try again in a moment.";
  if (status >= 500) return "The kuso server hit an unexpected error. Try again; if it keeps happening, check the server logs.";
  return null;
}

function fromKuso(body: unknown): boolean {
  return typeof body === "object" && body !== null && "error" in body && typeof body.error === "string" && body.error.trim() !== "";
}

// describeError turns anything thrown by api() (or elsewhere) into one
// sentence a person can act on. `fallback` is used when nothing more
// specific is known.
export function describeError(e: unknown, fallback: string): string {
  if (e instanceof ChangeRequested) return e.message;
  if (isNetworkError(e)) return NETWORK;
  if (isAbort(e)) return "The request took too long and was cancelled. Try again.";
  if (e instanceof ApiError) {
    const reason = stripWrap(e.message);
    // The production rule's refusal says what the caller can do instead
    // (another environment, a reference, ask an admin): always show it whole.
    if (e.code === PRODUCTION_ADMIN_REQUIRED && reason) return sentence(reason);
    const human = isHumanMessage(reason) ? sentence(clip(reason)) : null;
    // 401 and 5xx: the generic sentence is more useful than whatever the
    // server put there ("unauthorized", "kube: patch …"), except a short
    // human 5xx message, which we keep alongside.
    if (e.status === 401) return forStatus(401) ?? fallback;
    // Kuso answers 502-504 for something it depends on (a webhook, a
    // registry, S3), and its reason is what the user needs. A proxy in front
    // of a dead kuso sends no such envelope.
    if (e.status >= 502 && e.status <= 504 && fromKuso(e.body)) {
      if (human) return human;
      if (e.status === 502 && !BARE.has(reason.toLowerCase().replace(/[.!]+$/, ""))) return sentence(clip(reason));
    }
    if (e.status >= 500) {
      const base = forStatus(e.status) ?? fallback;
      return human && e.status === 500 ? `${base} (${human.replace(/\.$/, "")})` : base;
    }
    if (human) {
      // A wrong password or code is a 403 too, but it isn't about the role.
      if (e.status === 403 && /\b(incorrect|wrong|expired)\b/i.test(human)) return human;
      if (e.status === 403) return `You don't have permission to do that: ${human.charAt(0).toLowerCase()}${human.slice(1)}`;
      return human;
    }
    return forStatus(e.status) ?? fallback;
  }
  if (e instanceof Error && isHumanMessage(e.message)) return sentence(clip(e.message));
  if (typeof e === "string" && isHumanMessage(e)) return sentence(clip(e));
  return fallback;
}

export interface ToastErrorOptions {
  retry?: () => void;
  id?: string | number;
}

// toastError: `fallback` is the headline ("Couldn't save the alert rule"),
// describeError the detail. Retry is offered only for failures that can
// plausibly succeed on a second try.
export function toastError(e: unknown, fallback: string, opts: ToastErrorOptions = {}) {
  if (e instanceof ChangeRequested) return toast.success("Change requested", { id: opts.id, description: e.message });
  const detail = describeError(e, fallback);
  const retryable =
    isNetworkError(e) || isAbort(e) || (e instanceof ApiError && (e.status >= 500 || e.status === 429 || e.status === 409));
  // A production change that needs a project admin can go to one.
  const proposal = canPropose(e)
    ? {
        label: "Request this change",
        onClick: () => {
          proposeChange(e).then(
            (msg) => toast.success(msg),
            (err: unknown) => toastError(err, "Couldn't send the request"),
          );
        },
      }
    : undefined;
  return toast.error(fallback, {
    id: opts.id,
    description: detail === fallback ? undefined : detail,
    action: proposal ?? (opts.retry && retryable ? { label: "Retry", onClick: opts.retry } : undefined),
  });
}
