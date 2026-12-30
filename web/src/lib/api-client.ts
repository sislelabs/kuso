import { env } from "./env";
import { changeRequestOf, requestModePath } from "./requestMode";

export class ApiError extends Error {
  status: number;
  body: unknown;
  // Machine-readable code from the server's JSON error envelope
  // {"error": "...", "code": "not_found"|"conflict"|...}. Undefined
  // for older servers / non-envelope bodies.
  code?: string;
  // The request that failed, so a refused production change can be sent
  // to a project admin as it was (proposeChange).
  request?: { method: string; path: string; body?: unknown };
  constructor(status: number, body: unknown, message: string) {
    // The server's canonical error shape is the JSON envelope
    // {error, code} (writeErr). The other tiers stay for backward
    // compat: plain-text bodies from older servers / proxies, and
    // {message} from upstream shapes. Falls back to the raw status
    // text when nothing better is there.
    const friendly =
      (body && typeof body === "object" && "error" in body && typeof (body as { error: unknown }).error === "string" && (body as { error: string }).error) ||
      (typeof body === "string" && body.trim() !== "" && !looksLikeHTML(body) && body.trim()) ||
      (body && typeof body === "object" && "message" in body && typeof (body as { message: unknown }).message === "string" && (body as { message: string }).message) ||
      (typeof body === "string" && looksLikeHTML(body) && status >= 502 && status <= 504 ? `The server didn't answer (${status})` : message);
    super(friendly as string);
    this.status = status;
    this.body = body;
    if (body && typeof body === "object" && "code" in body && typeof (body as { code: unknown }).code === "string") {
      this.code = (body as { code: string }).code;
    }
  }
}

// A proxy in front of kuso (Traefik, Cloudflare) answers errors with an
// HTML page, which is markup to the user, not a message.
function looksLikeHTML(body: string): boolean {
  return /^\s*<(!doctype|html|head|body)\b/i.test(body);
}

// isUnroutedEndpoint: the server has no such route, so it is older than the
// endpoint. Its router answers "no API route …" / "method … not allowed"
// (very old servers: "404 page not found"). A 404 from a handler, such as a
// missing environment, is a real answer and must be shown as one.
export function isUnroutedEndpoint(e: unknown): boolean {
  if (!(e instanceof ApiError) || (e.status !== 404 && e.status !== 405)) return false;
  return /^(no API route |method \S+ not allowed|40[45]( |$))/.test(e.message);
}

// clearJwt asks the server to drop the session cookie. POST /auth/logout
// sets Max-Age=-1 so the browser evicts it. The previous local-storage
// path is gone.
// Resolves false when the server dropped the cookie but answered 503: it
// could not revoke the session, which stays valid until it expires.
export async function clearJwt(): Promise<boolean> {
  if (typeof window === "undefined") return true;
  try {
    const res = await fetch(`${env.apiBase}/api/auth/logout`, {
      method: "POST",
      credentials: "include",
    });
    return res.status !== 503;
  } catch {
    /* network — UI clears state regardless */
    return true;
  }
}

// Cache-bust on server roll. Every API response carries
// X-Kuso-Server-Version. We pin the first value seen for the session
// and watch for drift; once observed, the next route change in the
// app triggers a hard reload so the browser picks up the new JS
// chunks. We don't reload mid-action — a save-in-flight shouldn't
// vanish — only on the next user-initiated navigation.
//
// `versionMismatch` is set once and never unset. It's read by the
// router-level <ServerVersionGuard /> on each pathname change.
let firstServerVersion: string | null = null;
let versionMismatch = false;
const versionListeners = new Set<() => void>();

function observeServerVersion(v: string | null) {
  if (!v) return;
  if (firstServerVersion === null) {
    firstServerVersion = v;
    return;
  }
  if (v !== firstServerVersion && !versionMismatch) {
    versionMismatch = true;
    versionListeners.forEach((cb) => {
      try {
        cb();
      } catch {
        /* listener errors must not break the api call */
      }
    });
  }
}

export function getServerVersionMismatch(): boolean {
  return versionMismatch;
}

export function getPinnedServerVersion(): string | null {
  return firstServerVersion;
}

export function onServerVersionMismatch(cb: () => void): () => void {
  versionListeners.add(cb);
  if (versionMismatch) cb();
  return () => versionListeners.delete(cb);
}

// X-Kuso-Warning: a write succeeded but a follow-up step didn't (e.g.
// an addon landed but the env refresh failed). Reported for non-GET
// calls only; the QueryProvider turns each one into a warning toast.
export interface ApiWarning {
  method: string;
  path: string;
  message: string;
}

const warningListeners = new Set<(w: ApiWarning) => void>();

export function onApiWarning(cb: (w: ApiWarning) => void): () => void {
  warningListeners.add(cb);
  return () => {
    warningListeners.delete(cb);
  };
}

function observeWarning(method: string, path: string, res: Response) {
  const message = res.headers.get("X-Kuso-Warning");
  if (!message || method === "GET" || !res.ok) return;
  warningListeners.forEach((cb) => {
    try {
      cb({ method, path, message });
    } catch {
      /* listener errors must not break the api call */
    }
  });
}

// X-Kuso-Db: "unavailable" rides every API answer while kuso-server can't
// reach its control-plane Postgres. Reads served from the cluster keep
// working; the shell shows a banner instead of a page of failed requests.
let controlPlaneDBDown = false;
const controlPlaneDBListeners = new Set<(down: boolean) => void>();

function observeControlPlaneDB(res: Response) {
  const down = res.headers.get("X-Kuso-Db") === "unavailable";
  // Only kuso-server can say the database is back; a proxy's answer can't.
  if (down === controlPlaneDBDown || (!down && !res.headers.get("X-Kuso-Server-Version"))) return;
  controlPlaneDBDown = down;
  controlPlaneDBListeners.forEach((cb) => {
    try {
      cb(down);
    } catch {
      /* listener errors must not break the api call */
    }
  });
}

export function getControlPlaneDBDown(): boolean {
  return controlPlaneDBDown;
}

export function onControlPlaneDB(cb: (down: boolean) => void): () => void {
  controlPlaneDBListeners.add(cb);
  return () => {
    controlPlaneDBListeners.delete(cb);
  };
}

// Since when no request has reached kuso-server (nothing answered, or a
// proxy answered 502/503/504 for it); null while it answers. Pages keep
// showing what they last read, so the shell says how old that is.
let unreachableSince: number | null = null;
const unreachableListeners = new Set<(since: number | null) => void>();

function setUnreachable(since: number | null) {
  if ((since === null) === (unreachableSince === null)) return;
  unreachableSince = since;
  unreachableListeners.forEach((cb) => {
    try {
      cb(since);
    } catch {
      /* listener errors must not break the api call */
    }
  });
}

function observeReach(res: Response) {
  if (res.ok || res.headers.get("X-Kuso-Server-Version")) setUnreachable(null);
  else if (res.status >= 502 && res.status <= 504) setUnreachable(Date.now());
}

export function getUnreachableSince(): number | null {
  return unreachableSince;
}

export function onUnreachable(cb: (since: number | null) => void): () => void {
  unreachableListeners.add(cb);
  return () => {
    unreachableListeners.delete(cb);
  };
}

// Traefik answers "no available server" when no kuso-server replica is in
// service; say that instead of a bare 503.
function proxyNotReady(status: number, body: unknown): boolean {
  return status === 503 && typeof body === "string" && /no available server/i.test(body);
}

// Sliding login: while someone keeps using the app, ask the server at most
// once an hour to renew the session cookie. The server renews only past
// half the session's life (204 before that), so an unused session still
// expires on time. The last attempt is shared across tabs.
const SESSION_RENEW_PATH = "/api/auth/session/renew";
const SESSION_RENEW_EVERY_MS = 60 * 60 * 1000;
const SESSION_RENEW_KEY = "kuso.sessionRenewAt";
let sessionRenewAt = 0;

function readRenewAt(): number {
  try {
    return Math.max(sessionRenewAt, Number(window.localStorage.getItem(SESSION_RENEW_KEY)) || 0);
  } catch {
    return sessionRenewAt;
  }
}

function maybeRenewSession(path: string) {
  if (typeof window === "undefined" || path.startsWith("/api/auth/")) return;
  const now = Date.now();
  if (now - readRenewAt() < SESSION_RENEW_EVERY_MS) return;
  sessionRenewAt = now;
  try {
    window.localStorage.setItem(SESSION_RENEW_KEY, String(now));
  } catch {
    /* private window: the in-memory mark still throttles this tab */
  }
  fetch(`${env.apiBase}${SESSION_RENEW_PATH}`, { method: "POST", credentials: "include" }).catch(() => {
    /* the session keeps working until its own expiry */
  });
}

type Options = Omit<RequestInit, "body"> & { body?: unknown };

export async function api<T>(path: string, opts: Options = {}): Promise<T> {
  const proposed = requestModePath((opts.method ?? "GET").toUpperCase(), path);
  if (proposed) path = proposed;
  const headers = new Headers(opts.headers);
  if (opts.body !== undefined && !(opts.body instanceof FormData)) {
    headers.set("Content-Type", "application/json");
  }
  const res = await fetch(`${env.apiBase}${path}`, {
    ...opts,
    headers,
    body:
      opts.body === undefined
        ? undefined
        : opts.body instanceof FormData
          ? opts.body
          : JSON.stringify(opts.body),
    // Cookie-only session: every API call rides the session cookie
    // cookie via credentials:include. No Authorization header.
    credentials: "include",
  }).catch((e: unknown) => {
    if (!(e instanceof DOMException && e.name === "AbortError")) setUnreachable(Date.now());
    throw e;
  });
  observeReach(res);
  observeServerVersion(res.headers.get("X-Kuso-Server-Version"));
  observeWarning((opts.method ?? "GET").toUpperCase(), path, res);
  observeControlPlaneDB(res);
  if (res.ok) maybeRenewSession(path);
  if (res.status === 204) return undefined as T;
  const text = await res.text();
  let parsed: unknown = undefined;
  if (text.length > 0) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = text;
    }
  }
  if (!res.ok) {
    if (proxyNotReady(res.status, parsed)) {
      throw new ApiError(res.status, { error: "kuso server is not ready: no replica is in service. It may be restarting or waiting for its database. Try again in a minute.", code: "server_not_ready" }, "503");
    }
    const err = new ApiError(res.status, parsed, `${res.status} ${res.statusText}`);
    err.request = { method: (opts.method ?? "GET").toUpperCase(), path, body: opts.body instanceof FormData ? undefined : opts.body };
    throw err;
  }
  if (proposed) {
    const cr = changeRequestOf(res.status, parsed);
    if (cr) throw cr;
  }
  return parsed as T;
}

// canPropose: the production rule refused a change that may be sent to a
// project admin as a change request instead.
export function canPropose(e: unknown): e is ApiError & { request: NonNullable<ApiError["request"]> } {
  if (!(e instanceof ApiError) || e.code !== "production_admin_required" || !e.request || e.request.method === "GET") return false;
  const body = e.body;
  return !(body && typeof body === "object" && "proposable" in body && (body as { proposable: unknown }).proposable === false);
}

// proposeChange sends the refused request again as a change request and
// returns the server's message.
export async function proposeChange(e: ApiError & { request: NonNullable<ApiError["request"]> }, reason = ""): Promise<string> {
  const { method, path, body } = e.request;
  const q = new URLSearchParams({ propose: "1" });
  if (reason) q.set("proposeReason", reason);
  const res = await api<{ message?: string }>(`${path}${path.includes("?") ? "&" : "?"}${q.toString()}`, { method, body });
  return res?.message ?? "Sent to the project admins.";
}
