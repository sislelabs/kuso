import { useSyncExternalStore } from "react";

// Request mode: an editor turns it on for a project to make production
// changes anyway. Each change is sent with ?propose=1, so one the
// production rule refuses becomes a change request for the project admins
// instead (server: handlers/change_requests.go Propose), and one an editor
// may make is made. It lasts for the tab.
const requesting = new Set<string>();
const listeners = new Set<() => void>();

export function setRequestMode(project: string, on: boolean) {
  if (on) requesting.add(project);
  else requesting.delete(project);
  for (const l of listeners) l();
}

export function inRequestMode(project: string): boolean {
  return requesting.has(project);
}

export function useRequestMode(project: string): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => requesting.has(project),
    () => false,
  );
}

// requestModePath adds propose=1 to a change of a project in request mode.
export function requestModePath(method: string, path: string): string | null {
  if (method === "GET" || method === "HEAD") return null;
  const m = path.match(/^\/api\/projects\/([^/?]+)/);
  if (!m || !requesting.has(decodeURIComponent(m[1])) || /[?&]propose=/.test(path)) return null;
  return `${path}${path.includes("?") ? "&" : "?"}propose=1`;
}

// ChangeRequested: the change was not made, it waits for a project admin.
export class ChangeRequested extends Error {
  readonly id: string;
  constructor(id: string) {
    super("Sent to the project admins as a change request. It is made when one of them approves it.");
    this.id = id;
  }
}

export function changeRequestOf(status: number, body: unknown): ChangeRequested | null {
  if (status !== 202 || !body || typeof body !== "object" || !("changeRequest" in body)) return null;
  const cr = (body as { changeRequest: unknown }).changeRequest;
  const id = cr && typeof cr === "object" && "id" in cr ? String((cr as { id: unknown }).id) : "";
  return new ChangeRequested(id);
}

export function __resetRequestModeForTests() {
  requesting.clear();
}
