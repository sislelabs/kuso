import { api } from "@/lib/api-client";

// GithubInstallation mirrors the server's wire shape — see
// server-go/internal/http/handlers/github.go. The CLI consumes the
// same fields, so flattening account.{login,type} and renaming repos
// → repositories is what the platform uses, not what felt natural at
// the time the web client was sketched.
export interface GithubInstallation {
  id: number;
  accountLogin: string;
  accountType: string;
  accountId: number;
  repositories: GithubRepo[];
}

export interface GithubRepo {
  id: number;
  name: string;
  fullName: string;
  defaultBranch: string;
  private: boolean;
  // Absent on servers that predate it and on repos cached before it.
  pushedAt?: string;
}

export interface InstallURLResponse {
  configured: boolean;
  url: string;
}

export interface DetectRuntimeResponse {
  runtime: "dockerfile" | "nixpacks" | "buildpacks" | "static";
  port: number;
  reason: string;
  // "Next.js", "Django", …; absent when the repo's own Dockerfile builds it.
  framework?: string;
}

export interface AddonSuggestion {
  kind: string;
  reason: string;
}

export async function getInstallURL(): Promise<InstallURLResponse> {
  return api("/api/github/install-url");
}

export async function listInstallations(): Promise<GithubInstallation[]> {
  return api("/api/github/installations");
}

// GithubRepoRef is the flat, non-admin repo list (GET /api/github/repos,
// gated on projects:create).
export interface GithubRepoRef {
  fullName: string;
  defaultBranch: string;
  installationId: number;
  pushedAt?: string;
}

export async function listRepos(): Promise<GithubRepoRef[]> {
  return api("/api/github/repos");
}

export async function detectRuntime(body: {
  installationId: number;
  owner: string;
  repo: string;
  branch: string;
  path?: string;
}): Promise<DetectRuntimeResponse> {
  return api("/api/github/detect-runtime", { method: "POST", body });
}

export async function scanAddons(body: {
  installationId: number;
  owner: string;
  repo: string;
  branch: string;
  path?: string;
}): Promise<{ suggestions: AddonSuggestion[] }> {
  return api("/api/github/scan-addons", { method: "POST", body });
}

// POST /api/github/check-repo: can the App installation read owner/repo?
// Always 200 for the read itself; ok:false carries the reason.
export interface CheckRepoAccessResponse {
  ok: boolean;
  error?: string;
  installationId?: number;
}

export async function checkRepoAccess(body: {
  installationId: number;
  owner: string;
  repo: string;
}): Promise<CheckRepoAccessResponse> {
  return api("/api/github/check-repo", { method: "POST", body });
}

// SetupStatus reports whether the GitHub App credentials are
// configured on this kuso instance. Used by /settings/github to
// switch between "configured" and "wizard" UI.
export interface SetupStatusResponse {
  configured: boolean;
  appId?: string;
  appSlug?: string;
}

export async function getSetupStatus(): Promise<SetupStatusResponse> {
  return api("/api/github/setup-status");
}

// ConfigureBody is the payload the /settings/github wizard posts. The
// privateKey is the multi-line PEM contents of the App's downloaded
// .pem file; we accept it raw, the server canonicalizes newlines.
export interface ConfigureBody {
  appId: string;
  appSlug: string;
  clientId: string;
  clientSecret: string;
  webhookSecret: string;
  privateKey: string;
  org?: string;
}

export interface ConfigureResponse {
  saved: boolean;
  restarted: boolean;
  message: string;
}

export async function configureGithub(body: ConfigureBody): Promise<ConfigureResponse> {
  return api("/api/github/configure", { method: "POST", body });
}

// ManifestResponse is the payload for the one-click "Create GitHub App"
// flow. The server builds a GitHub App manifest (the app spec: name,
// permissions, webhook URL, redirect_url, etc.) plus the postURL to
// POST it to (github.com/settings/apps/new or the org variant) and a
// CSRF state nonce. The web builds + auto-submits an HTML form to
// postURL with the manifest JSON — GitHub shows a confirmation, then
// redirects to our manifest-callback which exchanges the code, seeds
// the secret, and restarts kuso-server.
export interface ManifestResponse {
  manifest: unknown;
  postURL: string;
  state: string;
}

export async function getGithubManifest(org?: string): Promise<ManifestResponse> {
  return api<ManifestResponse>(
    "/api/github/manifest" + (org ? `?org=${encodeURIComponent(org)}` : ""),
  );
}

// InspectRepoResponse is POST /api/repos/inspect: what a repo URL looks
// like with no GitHub App involved. runtime is null when it couldn't be
// detected (non-GitHub host, rate limit); runtimeNote says why.
export interface InspectRepoResponse {
  defaultBranch: string;
  branches: string[];
  runtime: DetectRuntimeResponse | null;
  runtimeNote?: string;
}

// POST /api/launch/plan by URL, as `kuso launch <url>` asks it: the
// datastores the code looks like it needs. Public github.com repos only.
interface LaunchPlanAddons {
  addons: { kind: string; why: string }[];
}

// The plan reads only public repos, so a token means no suggestions; a
// failed read means none too.
export async function launchPlanAddons(body: {
  repoUrl: string;
  token?: string;
  branch?: string;
  path?: string;
}): Promise<AddonSuggestion[]> {
  if (body.token) return [];
  try {
    const plan = await api<LaunchPlanAddons>("/api/launch/plan", {
      method: "POST",
      body: { repoUrl: body.repoUrl, branch: body.branch, path: body.path },
    });
    return (plan.addons ?? []).map((a) => ({ kind: a.kind, reason: a.why }));
  } catch {
    return [];
  }
}

export async function inspectRepo(body: {
  url: string;
  token?: string;
  branch?: string;
  path?: string;
}): Promise<InspectRepoResponse> {
  return api("/api/repos/inspect", { method: "POST", body });
}

export interface DeployHook {
  enabled: boolean;
  url?: string;
  webhookSecret?: string;
}

function deployHookPath(project: string, service: string): string {
  return `/api/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/deploy-hook`;
}

export async function getDeployHook(project: string, service: string): Promise<DeployHook> {
  return api(deployHookPath(project, service));
}

export async function enableDeployHook(
  project: string,
  service: string,
  rotate = false,
): Promise<DeployHook> {
  return api(deployHookPath(project, service), { method: "POST", body: { rotate } });
}

export async function disableDeployHook(project: string, service: string): Promise<DeployHook> {
  return api(deployHookPath(project, service), { method: "DELETE" });
}
