"use client";

import { Cloud } from "lucide-react";
import { toast } from "sonner";
import { useProject } from "@/features/projects";
import { useService, useCanChangeService } from "@/features/services";
import { useSetAutoDeployPaused } from "@/features/builds";
import { useSetupStatus } from "@/features/github";
import { autoDeploySwitchCopy, pushDeployState, usePushRepoAccess } from "../AutoDeployBanner";
import { toastError } from "@/lib/errors";
import { CommandPreview } from "@/components/shared/CommandPreview";
import { Input } from "@/components/ui/input";
import { Section, Field, SwitchField, Callout, Code, EXEC_LOCK_HINT, monoInputClass, type SectionProps } from "./_primitives";

export function DeploySection({
  project,
  service,
  state,
  setState,
  canExec = true,
}: SectionProps & { project: string; service?: string }) {
  // The project's previews config, so "will my PR get its own URL?" is
  // answered here instead of in project settings.
  const proj = useProject(project);
  type ProjSpec = { previews?: { enabled?: boolean; ttlDays?: number } };
  const spec = (proj.data as { project?: { spec?: ProjSpec } } | undefined)?.project?.spec;
  const previewsOn = !!spec?.previews?.enabled;
  const ttlDays = spec?.previews?.ttlDays ?? 7;
  const branch = state.repoBranch.trim() || "main";
  // Image services never build: no branch ships, CI gating and PR previews
  // don't apply.
  const isImage = state.runtime === "image";

  return (
    <Section
      id="deploy"
      title="Deploy"
      icon={Cloud}
      description={
        isImage ? (
          "Saving a new image tag rolls it out to production. Pushes to a repository don't deploy this service."
        ) : (
          <>
            Successful builds of <Code>{branch}</Code> ship to production.
          </>
        )
      }
      footerNote="A new start command or time to finish rolls the pods in every environment it runs in."
    >
      {service && !isImage && <AutoDeploySwitch project={project} service={service} branch={branch} />}
      <Field
        label="Start command"
        hint={canExec ? "Overrides the image's CMD. Split on spaces. Blank uses the image default." : EXEC_LOCK_HINT}
        htmlFor="deploy-start-command"
      >
        <Input
          id="deploy-start-command"
          value={state.startCommand}
          onChange={(e) => setState((s) => ({ ...s, startCommand: e.target.value }))}
          placeholder="Image default"
          disabled={!canExec}
          className={monoInputClass}
          spellCheck={false}
        />
        <CommandPreview value={state.startCommand} />
      </Field>
      <Field
        label="Time to finish"
        hint="Seconds a pod may finish its work after it is told to stop, on a deploy or when its node is emptied. Raise it for workers with long jobs."
        htmlFor="deploy-stop-grace"
      >
        <Input
          id="deploy-stop-grace"
          type="number"
          inputMode="numeric"
          min={0}
          max={600}
          value={state.stopGrace}
          onChange={(e) => setState((s) => ({ ...s, stopGrace: e.target.value }))}
          placeholder="30"
          className={monoInputClass}
        />
      </Field>
      {!isImage && (
        <SwitchField
          label="Wait for CI"
          hint="Hold builds from pushes and PR previews until the commit's GitHub checks or GitLab pipeline jobs pass. A failing check cancels the build."
          on={state.waitForCI}
          onChange={(v) => setState((s) => ({ ...s, waitForCI: v }))}
        />
      )}
      {isImage ? null : previewsOn ? (
        <>
          <SwitchField
            label="Skip PR previews for this service"
            hint={`PR previews are on for this project: each PR gets its own environment, deleted when the PR closes or after ${ttlDays} idle days.`}
            on={state.previewsDisabled}
            onChange={(v) => setState((s) => ({ ...s, previewsDisabled: v }))}
          />
        </>
      ) : (
        <Callout>
          PR previews are off for this project.{" "}
          <a
            href={`/projects/${encodeURIComponent(project)}/settings`}
            className="text-[var(--text-primary)] underline underline-offset-2 hover:text-[var(--accent)]"
          >
            Turn them on in project settings
          </a>{" "}
          to give each pull request its own URL.
        </Callout>
      )}
    </Section>
  );
}

// AutoDeploySwitch saves on toggle instead of joining the form draft: it
// is an operational pause, and the Deployments tab's "Resume" flips the
// same field.
function AutoDeploySwitch({ project, service, branch }: { project: string; service: string; branch: string }) {
  const svc = useService(project, service);
  const proj = useProject(project);
  const gh = useSetupStatus();
  const setPaused = useSetAutoDeployPaused(project, service);
  const canWrite = useCanChangeService(project, service);
  const spec = svc.data?.spec;
  const projectRepoUrl = proj.data?.project.spec.defaultRepo?.url;
  const githubConfigured = gh.isSuccess ? gh.data.configured : undefined;
  const repoAccess = usePushRepoAccess(spec, projectRepoUrl, githubConfigured);
  if (!spec || spec.runtime === "image" || (spec.runtime === "worker" && spec.fromService)) return null;
  const paused = !!spec.autoDeployPaused;
  // The same verdict as the Deployments tab's banner.
  const push = pushDeployState({
    spec,
    projectRepoUrl,
    githubConfigured,
    repoAccess,
  });
  const copy = push ? autoDeploySwitchCopy(push) : { label: paused ? "Paused" : "Enabled" };
  return (
    <SwitchField
      label="Auto-deploy on push"
      hint={
        copy.blocked && !paused ? (
          <>{copy.blocked} Until then pushes don&apos;t build; redeploy by hand.</>
        ) : copy.unverified && !paused ? (
          <>{copy.unverified} Saves immediately.</>
        ) : paused ? (
          <>
            Paused: pushes to <Code>{branch}</Code> don&apos;t build. Manual deploys and PR previews still run. Saves
            immediately.
          </>
        ) : (
          <>
            Pushes to <Code>{branch}</Code> build and deploy this service. Saves immediately.
          </>
        )
      }
      on={!paused}
      stateLabel={copy.label}
      disabled={!canWrite || setPaused.isPending}
      onChange={(on) =>
        setPaused.mutate(!on, {
          onSuccess: () => toast.success(on ? "Auto-deploy resumed" : "Auto-deploy paused"),
          onError: (e) => toastError(e, on ? "Couldn't resume auto-deploy" : "Couldn't pause auto-deploy"),
        })
      }
    />
  );
}
