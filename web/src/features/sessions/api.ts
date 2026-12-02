import { api } from "@/lib/api-client";

// Agent sessions: the changes one X-Kuso-Session recorded (GET /api/sessions)
// and the undo of all of them, newest first (POST /api/sessions/{id}/undo).

export interface AgentSession {
  session: string;
  agent: string;
  user: string;
  tokenId?: string;
  first: string;
  last: string;
  changes: number;
  projects: string[];
}

export type UndoStepStatus = "planned" | "undone" | "refused" | "failed" | "skipped";

export interface UndoStep {
  revision: string;
  project: string;
  kind: string;
  name: string;
  summary: string;
  at: string;
  covers: number;
  status: UndoStepStatus;
  reason?: string;
}

export interface UndoSkip {
  at: string;
  action: string;
  project?: string;
  service?: string;
  message: string;
  reason: string;
}

export interface UndoReport {
  session: string;
  dryRun: boolean;
  steps: UndoStep[];
  notUndone: UndoSkip[];
  undone: number;
  stopped?: boolean;
}

export async function listSessions(): Promise<AgentSession[]> {
  return api<AgentSession[]>("/api/sessions?limit=50");
}

export async function planSessionUndo(session: string): Promise<UndoReport> {
  return api<UndoReport>(`/api/sessions/${encodeURIComponent(session)}/undo?dryRun=true`, { method: "POST" });
}

export async function undoSession(session: string): Promise<UndoReport> {
  return api<UndoReport>(`/api/sessions/${encodeURIComponent(session)}/undo`, { method: "POST" });
}
