"use client";

import { useState } from "react";
import { useRouter, useSearchParams } from "next/navigation";
import Link from "next/link";
import { useInstallURL, useGithubRepos, type GithubRepoRef } from "@/features/github";
import { QueryErrorState } from "@/components/shared/QueryErrorState";
import { useCreateProject, useProject, useProjects, useProjectsSummary } from "@/features/projects";
import { projectSlugFromRepo } from "@/features/projects/names";
import { Button, buttonVariants } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { CheckCircle2, Github, ArrowRight, ArrowDown, Rocket } from "lucide-react";
import { cn } from "@/lib/utils";
import { defaultServiceHost, useInstanceDomain } from "@/lib/default-host";
import { isUnroutedEndpoint } from "@/lib/api-client";
import { toastError } from "@/lib/errors";
import { useCan } from "@/features/auth";
import { welcomeProgress, type WelcomeProgress } from "./progress";
import { NextSteps } from "./NextSteps";
import type { ProjectSummaryItem } from "@/features/projects/api";

// Guided 3-step onboarding for users landing on a fresh kuso install.
// Before this, the path from "I just signed up" to "I have a service
// running" was four screens of empty states with no guidance — users
// either bounced or learned by trial and error.
//
// Step 1: install the GitHub App. We surface the install URL and a
// status-poller; once the user comes back from GitHub.com with at
// least one installation visible, we advance.
//
// Step 2: pick a repo. Inline list of repos under the chosen
// installation; clicking creates a project named after the repo and
// jumps to Step 3.
//
// Step 3: confirm. Lands on the new project's canvas with a banner
// pointing at "Add service" — the project exists, the user knows
// where the next click is.
//
// The page reads ?step= from the URL so it's bookmarkable + the
// back button works.

type Step = 1 | 2 | 3;

function parseStep(raw: string | null | undefined): Step | null {
  const n = raw ? parseInt(raw, 10) : NaN;
  return n === 1 || n === 2 || n === 3 ? n : null;
}

export default function WelcomePage() {
  const router = useRouter();
  const search = useSearchParams();
  const explicitStep = parseStep(search?.get("step"));
  const projectParam = search?.get("project") ?? "";
  // /api/github/repos (projects:create) rather than the admin-only
  // installations endpoints, so instance editors can onboard too.
  const repos = useGithubRepos();
  const repoList = repos.data ?? [];
  // Without a GitHub App the server has no such route: not set up, not broken.
  const reposError = repos.isError && !isUnroutedEndpoint(repos.error) ? repos.error : null;
  const installCount = new Set(repoList.map((r) => r.installationId)).size;
  const hasGitHub = installCount > 0;
  const [pickedInstall, setPickedInstall] = useState<number | null>(null);
  // Service counts come from the summary; the plain list is the fallback
  // on a server without it (deploy then never reads as done).
  const summary = useProjectsSummary();
  const projectList = useProjects();
  const settled = !repos.isPending && !summary.isPending && (!summary.isError || !projectList.isPending);
  const progress: WelcomeProgress | null = settled
    ? welcomeProgress(
        hasGitHub,
        summary.data
          ? summary.data.map((it) => ({
              name: it.project.metadata.name,
              createdAt: it.project.metadata.creationTimestamp,
              serviceCount: it.services.length,
            }))
          : (projectList.data ?? []).map((p) => ({
              name: p.metadata.name,
              createdAt: p.metadata.creationTimestamp,
              serviceCount: null,
            })),
      )
    : null;
  // Without ?step= the page waits for the data and opens on the first
  // step that isn't done, instead of flashing step 1.
  const step: Step | null = explicitStep ?? progress?.step ?? null;
  const project = projectParam || (explicitStep === null ? (progress?.project ?? "") : "");

  const setStep = (n: Step, params: Record<string, string> = {}) => {
    const usp = new URLSearchParams(search?.toString() ?? "");
    usp.set("step", String(n));
    for (const [k, v] of Object.entries(params)) {
      if (v) usp.set(k, v);
    }
    router.replace(`/welcome?${usp.toString()}`, { scroll: false });
  };

  return (
    <div className="mx-auto max-w-2xl px-4 py-6 sm:px-6 lg:p-8">
      <header className="mb-8">
        <h1 className="font-heading text-3xl font-bold">Welcome to kuso</h1>
        <p className="mt-2 text-sm text-[var(--text-secondary)]">
          Three steps from here to a running service. Leave whenever you like:{" "}
          <Link href="/projects" className="text-[var(--text-primary)] underline underline-offset-2 hover:text-[var(--accent)]">
            skip to the dashboard
          </Link>
          .
        </p>
      </header>

      {step === null ? (
        <>
          <Skeleton className="h-6 w-80 max-w-full" />
          <Skeleton className="mt-6 h-48 w-full" />
        </>
      ) : (
        <>
      <Stepper
        current={step}
        done={{
          1: progress?.done[1] ?? hasGitHub,
          2: (progress?.done[2] ?? false) || step > 2,
          3: progress?.done[3] ?? false,
        }}
        onSelect={(n) => setStep(n, n === 3 && project ? { project } : {})}
      />

      <div className="mt-6 rounded-xl border border-[var(--border-default)] bg-[var(--bg-elevated)] p-5 shadow-node sm:p-6">
        {step === 1 && (
          <Step1InstallGitHub
            installCount={installCount}
            isLoading={repos.isPending}
            isChecking={repos.isFetching}
            error={reposError}
            onCheckAgain={() => void repos.refetch()}
            onContinue={() => setStep(2)}
          />
        )}
        {step === 2 && (
          <Step2PickRepo
            repos={repoList}
            isLoading={repos.isPending}
            error={reposError}
            onRetry={() => void repos.refetch()}
            pickedInstall={pickedInstall}
            onPickInstall={setPickedInstall}
            onPicked={(p) => setStep(3, { project: p })}
          />
        )}
        {step === 3 &&
          (!projectParam && progress?.allDeployed ? <AllSet hasGitHub={hasGitHub} projects={summary.data ?? []} /> : <Step3Deploy project={project} />)}
      </div>
        </>
      )}

      <p className="mt-4 text-center text-[13px] text-[var(--text-secondary)]">
        Already migrating from Coolify? <Link href="/settings/import" className="text-[var(--accent)] underline underline-offset-2 hover:no-underline">Import from there</Link> instead.
      </p>
    </div>
  );
}

function Stepper({
  current,
  done,
  onSelect,
}: {
  current: Step;
  done: Record<Step, boolean>;
  onSelect: (n: Step) => void;
}) {
  const steps = [
    { id: 1 as Step, label: "Install GitHub App", done: done[1] },
    { id: 2 as Step, label: "Pick a repo", done: done[2] },
    { id: 3 as Step, label: "Deploy", done: done[3] },
  ];
  return (
    <ol aria-label="Progress" className="flex flex-wrap items-center gap-x-2 gap-y-2">
      {steps.map((s, i) => (
        <li key={s.id} className="flex items-center gap-2">
          <StepLabel
            step={s}
            current={s.id === current}
            onSelect={s.id !== current && (s.done || s.id < current) ? () => onSelect(s.id) : undefined}
          />
          {i < steps.length - 1 && (
            <ArrowRight aria-hidden className="mx-1 h-3.5 w-3.5 text-[var(--text-tertiary)]" />
          )}
        </li>
      ))}
    </ol>
  );
}

function StepLabel({
  step,
  current,
  onSelect,
}: {
  step: { id: Step; label: string; done: boolean };
  current: boolean;
  onSelect?: () => void;
}) {
  const inner = (
    <>
      <span
        className={cn(
          "inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full border text-xs font-medium tabular-nums",
          step.done
            ? "border-[var(--success)]/40 bg-[var(--success-subtle)] text-[var(--success)]"
            : current
              ? "border-[var(--accent)]/40 bg-[var(--accent-subtle)] text-[var(--accent)]"
              : "border-[var(--border-subtle)] text-[var(--text-tertiary)]"
        )}
      >
        {step.done ? <CheckCircle2 className="h-3.5 w-3.5" aria-hidden /> : step.id}
      </span>
      <span
        className={cn(
          "text-[13px]",
          current ? "font-medium text-[var(--text-primary)]" : "text-[var(--text-secondary)]",
          onSelect && "underline-offset-4 group-hover:text-[var(--text-primary)] group-hover:underline"
        )}
      >
        {step.label}
        {step.done && <span className="sr-only"> (done)</span>}
      </span>
    </>
  );
  if (!onSelect) {
    return (
      <span className="flex items-center gap-2" aria-current={current ? "step" : undefined}>
        {inner}
      </span>
    );
  }
  return (
    <button
      type="button"
      onClick={onSelect}
      className="group flex items-center gap-2 rounded-md outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus)]"
    >
      {inner}
    </button>
  );
}

// AllSet is step 3 when every project already runs a service: nothing
// to prompt for, so point at the places a returning user goes next.
function AllSet({ hasGitHub, projects }: { hasGitHub: boolean; projects: readonly ProjectSummaryItem[] }) {
  const canCreate = useCan("projects:create");
  return (
    <div className="space-y-5">
      <NextSteps hasGitHub={hasGitHub} projects={projects} />
      <div className="flex flex-wrap items-center gap-2">
        <Link href="/projects" className={buttonVariants({ size: "sm" })}>
          Open the dashboard
          <ArrowRight className="h-3 w-3" />
        </Link>
        {canCreate && (
          <Link href="/projects/new" className={buttonVariants({ variant: "secondary", size: "sm" })}>
            New project
          </Link>
        )}
      </div>
    </div>
  );
}

function Step1InstallGitHub({
  installCount,
  isLoading,
  isChecking,
  error,
  onCheckAgain,
  onContinue,
}: {
  installCount: number;
  isLoading: boolean;
  isChecking: boolean;
  error: unknown;
  onCheckAgain: () => void;
  onContinue: () => void;
}) {
  const installURL = useInstallURL();
  const ready = installCount > 0;
  return (
    <div>
      <div className="flex items-start gap-3">
        <Github className="mt-1 h-5 w-5 text-[var(--text-tertiary)]" />
        <div className="min-w-0 flex-1">
          <h2 className="text-base font-semibold tracking-tight">Install the kuso GitHub App</h2>
          <p className="mt-1 text-[13px] leading-relaxed text-[var(--text-secondary)]">
            kuso needs read access to your repos to clone them at build time and
            write commit statuses back. The app is installed on a per-org basis
            — pick the orgs/repos you want kuso to see; you can change this
            later on GitHub.
          </p>
        </div>
      </div>
      <div className="mt-5 flex flex-wrap items-center gap-3">
        {isLoading ? (
          <Skeleton className="h-8 w-40" />
        ) : error ? (
          <QueryErrorState what="GitHub repos" error={error} onRetry={onCheckAgain} className="w-full" />
        ) : ready ? (
          <>
            <span className="inline-flex items-center gap-1.5 rounded-md bg-[var(--success-subtle)] px-2 py-1 text-xs font-medium text-[var(--success)]">
              <CheckCircle2 className="h-3.5 w-3.5" aria-hidden />
              {installCount} installation{installCount === 1 ? "" : "s"} found
            </span>
            <Button onClick={onContinue} size="sm">
              Continue
              <ArrowRight className="h-3 w-3" />
            </Button>
          </>
        ) : (
          <>
            {installURL.data?.url ? (
              <a
                href={installURL.data.url}
                target="_blank"
                rel="noopener noreferrer"
                className={buttonVariants({ size: "sm" })}
              >
                <Github className="h-3.5 w-3.5" />
                Install on GitHub
              </a>
            ) : installURL.isError ? (
              // Non-admins 403 on /api/github/install-url, and the
              // /settings/github page is admin-only too. The previous
              // copy said "ask an admin" with no path forward — UX
              // P0-A from the pass-4 review. Now we offer a real
              // alternative: deploy a pre-built image (no GitHub App
              // needed; the runtime=image path landed alongside this
              // change). Plus a mailto fallback so a user on a fresh
              // install can ping the admin without leaving the page.
              <div className="space-y-2">
                <p className="text-[13px] text-[var(--text-secondary)]">
                  Installing the GitHub App needs an admin. Two ways forward:
                </p>
                <div className="flex flex-wrap items-center gap-2">
                  <Link
                    href="/projects/new"
                    className={buttonVariants({ variant: "secondary", size: "sm" })}
                  >
                    Deploy a pre-built image →
                  </Link>
                  <a
                    href="mailto:?subject=kuso GitHub App install request&body=Hi%20%E2%80%94%20I%27d%20like%20to%20deploy%20a%20service%20on%20our%20kuso%20instance%20but%20the%20GitHub%20App%20isn%27t%20installed%20yet.%20Could%20you%20configure%20it%20at%20%2Fsettings%2Fgithub%3F%20Thanks!"
                    className="inline-flex h-8 items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-transparent px-3 text-xs font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
                  >
                    Email an admin
                  </a>
                </div>
              </div>
            ) : (
              <span className="text-[13px] text-[var(--text-secondary)]">
                The GitHub App isn&apos;t configured yet.{" "}
                <Link href="/settings/github" className="text-[var(--accent)] hover:underline">
                  Configure it
                </Link>{" "}
                first.
              </span>
            )}
            <Button onClick={onCheckAgain} variant="outline" size="sm" disabled={isChecking}>
              {isChecking ? "Checking…" : "Check again"}
            </Button>
            <Button onClick={onContinue} variant="outline" size="sm">
              Skip — I&apos;ll do this later
            </Button>
          </>
        )}
      </div>
    </div>
  );
}

function Step2PickRepo({
  repos,
  isLoading,
  error,
  onRetry,
  pickedInstall,
  onPickInstall,
  onPicked,
}: {
  repos: GithubRepoRef[];
  isLoading: boolean;
  error: unknown;
  onRetry: () => void;
  pickedInstall: number | null;
  onPickInstall: (id: number | null) => void;
  onPicked: (project: string) => void;
}) {
  const existingProjects = useProjects();
  // One entry per installation, labelled by the owner of its first repo.
  const installations = Array.from(
    new Map(repos.map((r) => [r.installationId, r.fullName.split("/")[0]])),
    ([id, accountLogin]) => ({ id, accountLogin }),
  );
  const installID = pickedInstall ?? installations[0]?.id ?? null;
  const installRepos = repos.filter((r) => r.installationId === installID);
  const createProject = useCreateProject();
  const [busyRepo, setBusyRepo] = useState<string | null>(null);

  if (isLoading) {
    return <Skeleton className="h-40 w-full" />;
  }
  if (error) {
    return <QueryErrorState what="GitHub repos" error={error} onRetry={onRetry} />;
  }
  if (installations.length === 0) {
    return (
      <div className="space-y-3">
        <p className="text-sm text-[var(--text-secondary)]">
          No GitHub installations yet. You can install the kuso GitHub
          App first, or start a project without a repo and connect one
          later from its service settings.
        </p>
        <div className="flex flex-wrap items-center gap-2">
          <Link
            href="/welcome?step=1"
            className={buttonVariants({ variant: "secondary", size: "sm" })}
          >
            <ArrowRight className="h-3 w-3 rotate-180" aria-hidden />
            Back to step 1
          </Link>
          <Link
            href="/projects/new"
            className={buttonVariants({ size: "sm" })}
          >
            Start without a repo
            <ArrowRight className="h-3 w-3" />
          </Link>
        </div>
      </div>
    );
  }

  const onPick = async (repo: GithubRepoRef) => {
    setBusyRepo(repo.fullName);
    try {
      // Project slug from the repo name, adjusted to what the server
      // accepts and clear of existing project names.
      const taken = new Set((existingProjects.data ?? []).map((p) => p.metadata.name));
      const slug = projectSlugFromRepo(repo.fullName.split("/")[1] ?? repo.fullName, taken);
      // GithubRepoRef doesn't carry the full HTTPS URL; we synthesise it
      // from fullName since GitHub installations always live on
      // github.com (kuso doesn't yet support GHE Server).
      const repoURL = `https://github.com/${repo.fullName}`;
      await createProject.mutateAsync({
        name: slug,
        description: `Imported from ${repo.fullName}`,
        defaultRepo: {
          url: repoURL,
          defaultBranch: repo.defaultBranch,
        },
        github: installID ? { installationId: installID } : undefined,
        // A new project has no staging env to base previews on; the server
        // refuses to turn them on until it has one.
        previews: { enabled: false },
      });
      onPicked(slug);
    } catch (err) {
      toastError(err, "Failed to create project");
    } finally {
      setBusyRepo(null);
    }
  };

  return (
    <div>
      <h2 className="text-base font-semibold tracking-tight">Pick a repo to start with</h2>
      <p className="mt-1 text-[13px] leading-relaxed text-[var(--text-secondary)]">
        We&apos;ll create a project named after the repo. You can add more
        services + repos to it from the canvas.
      </p>

      {installations.length > 1 && (
        <div className="mt-4 flex flex-wrap items-center gap-2">
          <span className="text-xs text-[var(--text-secondary)]">
            Account
          </span>
          {installations.map((inst) => (
            <button
              key={inst.id}
              type="button"
              onClick={() => onPickInstall(inst.id)}
              className={cn(
                "inline-flex h-8 items-center gap-1.5 rounded-md border px-3 font-mono text-xs",
                installID === inst.id
                  ? "border-[var(--accent)]/50 bg-[var(--accent-subtle)] text-[var(--accent)]"
                  : "border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)]"
              )}
            >
              {inst.accountLogin}
            </button>
          ))}
        </div>
      )}

      <ul className="mt-4 max-h-80 space-y-1 overflow-y-auto rounded-md border border-[var(--border-subtle)] bg-[var(--bg-primary)] p-1">
        {installRepos.map((r) => (
          <li key={r.fullName}>
            <button
              type="button"
              onClick={() => onPick(r)}
              disabled={busyRepo !== null}
              className="flex w-full items-center justify-between gap-3 rounded px-3 py-2.5 text-left text-[13px] outline-none hover:bg-[var(--bg-tertiary)] focus-visible:ring-2 focus-visible:ring-[var(--ring)] disabled:opacity-50"
            >
              <span className="flex min-w-0 items-center gap-2">
                <Github className="h-3.5 w-3.5 shrink-0 text-[var(--text-tertiary)]" aria-hidden />
                <span className="truncate font-mono">{r.fullName}</span>
              </span>
              {busyRepo === r.fullName ? (
                <span className="shrink-0 text-xs text-[var(--text-tertiary)]">Creating…</span>
              ) : (
                <ArrowDown className="h-3 w-3 -rotate-90 text-[var(--text-tertiary)]" />
              )}
            </button>
          </li>
        ))}
      </ul>

      <p className="mt-3 text-[13px] text-[var(--text-secondary)]">
        Or{" "}
        <Link href="/projects/new" className="text-[var(--accent)] hover:underline">
          start a project without a repo
        </Link>{" "}
        — connect repos to its services later.
      </p>
    </div>
  );
}

// Step3Deploy is the "you made it" landing screen. The project exists
// at this point (Step 2 already POSTed /api/projects); what's missing
// is the first service inside it. The previous version of /welcome
// just routed straight to the project canvas, which surfaced the
// "no services" empty state with no breadcrumb back to onboarding.
// Users would land there, stare at the empty grid, and bounce.
//
// Now: Step 3 anchors the wizard's final state. A bright "deploy your
// first service" CTA links into the service-create wizard for the
// new project, with a secondary link to open the project canvas as-is
// if the user wants to look around first. The route preserves
// ?step=3&project=<slug> so the back button returns here, not to the
// repo picker.
function Step3Deploy({ project }: { project: string }) {
  const instanceDomain = useInstanceDomain();
  const cr = useProject(project);
  if (!project) {
    // Defensive: if someone deep-links /welcome?step=3 with no
    // project we degrade to "go to dashboard" rather than rendering
    // a broken CTA that 404s.
    return (
      <div className="text-sm text-[var(--text-secondary)]">
        Project wasn&apos;t recorded. Head to the{" "}
        <Link href="/projects" className="text-[var(--accent)] underline underline-offset-2 hover:no-underline">
          dashboard
        </Link>{" "}
        to find what you created.
      </div>
    );
  }
  const projectPath = `/projects/${encodeURIComponent(project)}`;
  const exampleHost = defaultServiceHost("web", project, cr.data?.project.spec.baseDomain ?? "", instanceDomain || "<kuso-domain>");
  const addServicePath = `${projectPath}/services/new`;
  return (
    <div>
      <div className="flex items-start gap-3">
        <CheckCircle2 className="mt-1 h-5 w-5 text-[var(--success)]" />
        <div className="min-w-0 flex-1">
          <h2 className="text-base font-semibold tracking-tight">
            Project <span className="font-mono">{project}</span> created
          </h2>
          <p className="mt-1 text-[13px] leading-relaxed text-[var(--text-secondary)]">
            One more click. Pick the part of the repo to deploy first
            — kuso will detect the runtime (Dockerfile / nixpacks /
            static) and start a build immediately.
          </p>
        </div>
      </div>

      <div className="mt-5 rounded-md border border-[var(--accent)]/30 bg-[var(--accent-subtle)] p-4">
        <div className="flex items-start gap-3">
          <Rocket className="mt-0.5 h-4 w-4 text-[var(--accent)]" />
          <div className="min-w-0 flex-1">
            <div className="text-sm font-medium text-[var(--text-primary)]">
              Deploy your first service
            </div>
            <p className="mt-1 text-[13px] text-[var(--text-secondary)]">
              The first build typically finishes in 60–90s. While it
              runs, you can configure env vars, attach a Postgres
              addon, or wire a custom domain.
            </p>
            <div className="mt-3 flex flex-wrap items-center gap-2">
              <Link
                href={addServicePath}
                className={buttonVariants({ size: "sm" })}
              >
                Add service
                <ArrowRight className="h-3 w-3" />
              </Link>
              <Link
                href={projectPath}
                className={buttonVariants({ variant: "secondary", size: "sm" })}
              >
                Open project canvas
              </Link>
            </div>
          </div>
        </div>
      </div>

      <p className="mt-4 text-[13px] text-[var(--text-secondary)]">
        Tip: each service gets its own URL
        {!cr.isPending && (
          <>
            , e.g. a service named web is served at <code className="font-mono text-xs">{exampleHost}</code>
          </>
        )}
        . Bring your own domain under <Link href={`${projectPath}/settings`} className="text-[var(--accent)] underline underline-offset-2 hover:no-underline">project settings</Link>.
      </p>
    </div>
  );
}
