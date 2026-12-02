// Change requests: production changes an editor asked a project admin to
// make. Approving replays the stored request as the admin.
import { api } from "@/lib/api-client";

export type ChangeRequestStatus = "pending" | "applying" | "applied" | "failed" | "rejected" | "withdrawn" | "expired" | "stale";

export interface ChangeRequest {
  id: string;
  project: string;
  method: string;
  path: string;
  query?: string;
  body?: string;
  summary: string;
  reason?: string;
  requestedBy: string;
  requesterName: string;
  status: ChangeRequestStatus;
  deciderName?: string;
  decidedAt?: string;
  note?: string;
  resultStatus?: number;
  resultMessage?: string;
  createdAt: string;
  expiresAt: string;
}

export const changeRequestsQueryKey = (project: string) => ["change-requests", project] as const;

export async function listChangeRequests(project: string): Promise<ChangeRequest[]> {
  return (await api<ChangeRequest[] | null>(`/api/change-requests?project=${encodeURIComponent(project)}`)) ?? [];
}

export async function decideChangeRequest(id: string, decision: "approve" | "reject", note = ""): Promise<ChangeRequest> {
  const res = await api<{ changeRequest: ChangeRequest }>(`/api/change-requests/${encodeURIComponent(id)}/${decision}`, {
    method: "POST",
    body: { note },
  });
  return res.changeRequest;
}
