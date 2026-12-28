"use client";

import { SETTINGS_NAV } from "@/components/settings/nav";
import Link from "next/link";
import { useRouter, usePathname, useSearchParams } from "next/navigation";
import { useMemo, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import {
  Avatar,
  AvatarFallback,
  AvatarImage,
} from "@/components/ui/avatar";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/ui/command";
import { Logo } from "@/components/shared/Logo";
import { useCan, useSession, useSignOut, useCanOnProject, Perms } from "@/features/auth";
import {
  useProjects,
  useProjectsSummary,
  useEnvGroups,
  useAddons,
  useProject,
  deleteEnvGroup,
  envGroupsQueryKey,
} from "@/features/projects";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { envGroupLabel } from "@/lib/env-group";
import { guardLeave } from "@/lib/unsaved-guard";
import { addonPageEnv, envSwitchHref, projectCanvasHref, resourceFromPath } from "@/components/service/workspace/hrefs";
import { pullRequestUrl } from "@/lib/pull-request-url";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { useRouteParams } from "@/lib/dynamic-params";
import { cn } from "@/lib/utils";
import {
  Check,
  ChevronDown,
  LogOut,
  Plus,
  User as UserIcon,
  KeyRound,
  Settings,
  Users,
  Trash2,
  GitPullRequest,
  Keyboard,
  Monitor,
  Moon,
  Sun,
  AlertTriangle,
  LayoutGrid,
  GitBranch,
} from "lucide-react";
import { TONE_CLASSES, type StatusTone } from "@/lib/status";
import { buildCardModel } from "@/components/project/list/projectCardModel";
import { projectUptimeOf, useFleetUptimeChecks, useProjectUptime } from "@/features/uptime";
import { projectDomainsOf, useFleetDomains } from "@/features/projects/liveDomain";
import { useTheme } from "next-themes";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { Kbd } from "@/components/ui/kbd";
import { openShortcutsHelp, useSingleKeyShortcuts } from "@/lib/shortcuts";
import { classifyError } from "@/lib/error-kind";
import { NotificationsButton } from "./Notifications";
import { useQueryClient } from "@tanstack/react-query";
import { ServersPopover } from "./ServersPopover";
import { CommandTrigger } from "@/components/command/CommandPalette";
import { NewEnvironmentDialog } from "./NewEnvironmentDialog";

// TopNav is the persistent shell across every authenticated page. Left:
// the mark in its own cell, then the location capsule (project → env, or
// Settings → section). Middle: the page's own controls. Right: search,
// cluster nodes + notifications, account (which holds settings, theme and
// shortcuts). Below sm the global actions move to <MobileNav>.
export function TopNav() {
  const params = useRouteParams<{ project: string }>(["project"]);
  const currentProject = params.project ?? "";
  const pathname = usePathname() ?? "";
  const inSettings = pathname === "/settings" || pathname.startsWith("/settings/");
  const settingsCrumbs = inSettings ? settingsBreadcrumb(pathname) : null;
  // A project URL that 404s gets no env switcher or settings cog — they'd
  // offer actions on something that isn't there.
  const projectQuery = useProject(currentProject);
  const projectMissing = projectQuery.isError && classifyError(projectQuery.error) === "not-found";
  const projectScoped = !!currentProject && !settingsCrumbs && !projectMissing;

  return (
    <header className="sticky top-0 z-40 flex h-12 shrink-0 items-center gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-primary)] pr-2 sm:gap-3 sm:pr-3 lg:pr-4">
      <nav aria-label="Location" className="flex h-full min-w-0 items-center gap-2 sm:shrink-0 sm:gap-3">
        {/* The mark sits in its own cell, like the corner of a title block. */}
        <Link
          href="/projects"
          aria-label="kuso — all projects"
          className="flex h-full w-11 shrink-0 items-center justify-center border-r border-[var(--border-subtle)] outline-none hover:bg-[var(--bg-secondary)] focus-visible:bg-[var(--bg-secondary)] sm:w-12"
        >
          <Logo showText={false} className="[&_svg]:size-[22px]" />
        </Link>

        {/* Where you are, read as one address: project, then environment.
            No project picker on /settings/* — it would claim a project is
            in scope when none is. */}
        <div className="flex h-8 min-w-0 items-center rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-0.5">
          {!settingsCrumbs && <ProjectPicker currentProject={currentProject} />}

          {/* Shown on phones too: every project and service view is scoped
              to the env picked here. */}
          {projectScoped && (
            <Segment>
              <EnvironmentSwitcher project={currentProject} />
              <NonProdChip project={currentProject} />
            </Segment>
          )}

          {/* "Settings for the thing in scope" — the only visible path to
              project-level destructive actions and preview TTLs. */}
          {projectScoped && (
            <NavIconLink
              href={`/projects/${encodeURIComponent(currentProject)}/settings`}
              label="Project settings"
              className="ml-0.5 hidden sm:inline-flex"
            >
              <Settings />
            </NavIconLink>
          )}

          {settingsCrumbs?.map((c, i) => (
            <span
              key={c.href ?? c.label}
              className={cn("flex min-w-0 items-center", i > 0 && "sm:border-l sm:border-[var(--border-subtle)] sm:pl-0.5 sm:ml-0.5", i === 0 && settingsCrumbs.length > 1 && "hidden sm:flex")}
            >
              {c.href ? (
                <Link
                  href={c.href}
                  className="inline-flex h-7 items-center gap-1.5 rounded-md px-2 text-[13px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
                >
                  <Settings className="size-3.5" aria-hidden />
                  {c.label}
                </Link>
              ) : (
                <span aria-current="page" className="inline-flex h-7 min-w-0 items-center gap-1.5 px-2 text-[13px] font-medium text-[var(--text-primary)]">
                  {settingsCrumbs.length === 1 && <Settings className="size-3.5 text-[var(--text-tertiary)]" aria-hidden />}
                  <span className="truncate">{c.label}</span>
                </span>
              )}
            </span>
          ))}
        </div>
      </nav>

      {/* The current page's own controls (the project view's toggle and
          stats), portalled in via <TopNavPortal>. */}
      <div
        ref={setSlot}
        role="group"
        aria-label="Page controls"
        className="hidden min-w-0 shrink items-center sm:flex sm:empty:hidden"
      />

      {/* One tab stop for the global actions; arrows move along the row. */}
      <div role="group" aria-label="Global actions" className="ml-auto flex shrink-0 items-center gap-1.5 sm:gap-2">
        {/* Search + global actions live in the bottom bar on phones,
            unless the screen is too short for one. */}
        <div className="hidden w-64 xl:block 2xl:w-80">
          <CommandTrigger wide />
        </div>
        <div className="hidden sm:flex xl:hidden shortest:max-xl:flex">
          <CommandTrigger />
        </div>
        {/* Cluster health and what needs you, read together. */}
        <div className="hidden h-8 items-center gap-px rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-0.5 sm:flex shortest:flex">
          <div className="contents shortest:max-sm:hidden">
            <ServersPopover />
          </div>
          <NotificationsButton className="h-7 min-w-7" />
        </div>
        <UserMenu />
      </div>
    </header>
  );
}

let slotEl: HTMLDivElement | null = null;
const slotListeners = new Set<() => void>();
function setSlot(el: HTMLDivElement | null) {
  slotEl = el;
  slotListeners.forEach((l) => l());
}
function subscribeSlot(l: () => void) {
  slotListeners.add(l);
  return () => {
    slotListeners.delete(l);
  };
}

// TopNavPortal renders a page's controls into the top bar, so a page can
// add its toolbar without a second header row. Shown from sm up.
export function TopNavPortal({ children }: { children: React.ReactNode }) {
  const el = useSyncExternalStore(subscribeSlot, () => slotEl, () => null);
  return el ? createPortal(children, el) : null;
}

// NonProdChip flags a non-production env next to the switcher; the full
// reminder (what a clone did and didn't copy) opens in a popover.
function NonProdChip({ project }: { project: string }) {
  const search = useSearchParams();
  const env = search?.get("env") ?? "production";
  if (env === "production") return null;
  const isPreview = env.startsWith("pr-") || env.startsWith("preview-");
  const isBranchEnv = env.startsWith("preview-br-");
  const label = isBranchEnv ? "Branch preview" : isPreview ? "Preview" : "Non-production";
  return (
    <Popover>
      <PopoverTrigger
        aria-label={`${label} environment: what this means`}
        className={cn(
          "ml-1 inline-flex h-6 shrink-0 items-center gap-1 rounded-md border px-1.5 text-xs font-medium",
          isPreview
            ? "border-[var(--info)]/30 bg-[var(--info-subtle)] text-[var(--info)]"
            : "border-[var(--warning)]/30 bg-[var(--warning-subtle)] text-[var(--warning)]",
        )}
      >
        {isPreview ? <GitPullRequest aria-hidden className="size-3" /> : <AlertTriangle aria-hidden className="size-3" />}
        <span className="hidden md:inline">{label}</span>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-80 gap-2 rounded-md p-3 text-xs leading-relaxed text-[var(--text-secondary)]">
        <p>
          You&apos;re viewing <span className="font-mono text-[var(--text-primary)]">{env}</span> in{" "}
          <span className="font-mono">{project}</span>.
        </p>
        {isBranchEnv ? (
          <p>
            This is a branch environment: every push to its branch deploys here. It is removed when the branch is
            deleted or after a stretch without pushes, with its own databases.
          </p>
        ) : isPreview ? (
          <p>This is a PR-driven preview env. It closes automatically when the PR is merged or closed.</p>
        ) : (
          <>
            <p>
              This env was cloned from production. Env vars were copied verbatim;{" "}
              <span className="font-medium text-[var(--text-primary)]">addon refs were rewritten only for &quot;fresh&quot; addons</span>.
            </p>
            <p>
              Fresh addons already lived in this env, so their conn-secrets point at its own databases. Addons it
              didn&apos;t have were inherited and still point at production data: they read fine but are dangerous to
              write to.
            </p>
            <p>
              Open each service&apos;s <span className="font-mono">Variables</span> tab and confirm they point at the right
              secrets before sharing the URL.
            </p>
          </>
        )}
      </PopoverContent>
    </Popover>
  );
}

const navIcon =
  "inline-flex size-8 shrink-0 items-center justify-center rounded-md text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] [&_svg]:size-4";

function NavIconLink({
  href,
  label,
  className,
  children,
}: {
  href: string;
  label: string;
  className?: string;
  children: React.ReactNode;
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={<Link href={href} aria-label={label} className={cn(navIcon, "size-7 text-[var(--text-tertiary)] [&_svg]:size-3.5", className)} />}
      >
        {children}
      </TooltipTrigger>
      <TooltipContent side="bottom">{label}</TooltipContent>
    </Tooltip>
  );
}

// settingsBreadcrumb returns the crumbs to render for /settings/* paths.
// "Settings" is a link back to the index; the trailing crumb is the
// current section (Profile, Tokens, Cluster nodes, etc.) and is not a
// link because it's where we already are.
function settingsBreadcrumb(pathname: string): { label: string; href?: string }[] {
  const segs = pathname.replace(/^\/+|\/+$/g, "").split("/");
  // segs[0] === "settings"; segs[1] is the section.
  const section = segs[1];
  // Titles come from the settings nav so a new page can't be missing
  // here; "roles" predates the nav and redirects to groups.
  const labels: Record<string, string> = { roles: "Roles" };
  for (const item of SETTINGS_NAV) labels[item.href.split("/")[2] ?? ""] = item.title;
  if (!section) return [{ label: "Settings" }];
  const out: { label: string; href?: string }[] = [
    { label: "Settings", href: "/settings" },
  ];
  if (section && labels[section]) {
    out.push({ label: labels[section] });
  }
  return out;
}

// Segment is one division of the location capsule: a hairline on its
// left, then its controls.
function Segment({ children, className }: { children: React.ReactNode; className?: string }) {
  return (
    <span className={cn("ml-0.5 flex shrink-0 items-center border-l border-[var(--border-subtle)] pl-0.5", className)}>
      {children}
    </span>
  );
}

function ProjectPicker({ currentProject }: { currentProject: string }) {
  const canCreate = useCan("projects:create");
  const projects = useProjects();
  const router = useRouter();
  const [open, setOpen] = useState(false);

  const sorted = useMemo(() => {
    const list = projects.data ?? [];
    return [...list].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name));
  }, [projects.data]);

  const label = currentProject || "All projects";
  // Health per project from the batched summary the home page polls;
  // neutral until it has loaded (never a guessed green). It covers the
  // whole fleet, so it is only read while the list is open; the closed
  // picker's dot comes from the project's own describe, which the page
  // already polls.
  const summary = useProjectsSummary({ enabled: open });
  const current = useProject(currentProject);
  const currentUptime = useProjectUptime(currentProject);
  const fleetUptime = useFleetUptimeChecks(open);
  const fleetDomains = useFleetDomains(open);
  const currentTone = useMemo(
    () => (current.data ? buildCardModel(current.data.project, current.data, currentUptime.data, projectDomainsOf(fleetDomains.data, current.data.project.metadata.name)).tone : "neutral"),
    [current.data, currentUptime.data, fleetDomains.data],
  );
  const tones = useMemo(() => {
    const m = new Map<string, StatusTone>();
    for (const item of summary.data ?? []) {
      const card = buildCardModel(item.project, item, projectUptimeOf(fleetUptime.data, item.project.metadata.name), projectDomainsOf(fleetDomains.data, item.project.metadata.name));
      m.set(card.name, card.tone);
    }
    return m;
  }, [summary.data, fleetUptime.data, fleetDomains.data]);
  const toneOf = (name: string): StatusTone => tones.get(name) ?? (name === currentProject ? currentTone : "neutral");

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        aria-label={`${label}, switch project`}
        className="inline-flex h-7 min-w-0 items-center gap-1.5 rounded-md px-2 text-[13px] font-semibold text-[var(--text-primary)] hover:bg-[var(--bg-tertiary)] data-[popup-open]:bg-[var(--bg-elevated)] data-[popup-open]:shadow-[var(--shadow-sm)]"
      >
        {currentProject ? (
          <span aria-hidden className={cn("size-1.5 shrink-0 rounded-full", TONE_CLASSES[currentTone].dot)} />
        ) : (
          <LayoutGrid className="size-3.5 shrink-0 text-[var(--text-tertiary)]" aria-hidden />
        )}
        <span className="truncate max-w-[34vw] sm:max-w-[96px] lg:max-w-[140px] xl:max-w-[200px]">{label}</span>
        <ChevronDown className="size-3.5 shrink-0 text-[var(--text-tertiary)]" aria-hidden />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-72 gap-0 rounded-md p-0">
        <Command>
          <CommandInput placeholder="Find a project…" className="h-9 text-[13px]" />
          <CommandList className="p-1">
            <CommandEmpty className="py-6 text-sm">No matching projects.</CommandEmpty>
            {sorted.length > 0 && (
              <CommandGroup
                heading="Projects"
                className="px-0 [&_[cmdk-group-heading]]:px-2 [&_[cmdk-group-heading]]:py-1.5 [&_[cmdk-group-heading]]:text-xs [&_[cmdk-group-heading]]:font-medium [&_[cmdk-group-heading]]:text-[var(--text-tertiary)]"
              >
                {sorted.map((p) => {
                  const name = p.metadata.name;
                  const active = name === currentProject;
                  return (
                    <CommandItem
                      key={name}
                      value={name}
                      onSelect={() => {
                        setOpen(false);
                        const href = `/projects/${encodeURIComponent(name)}`;
                        guardLeave(href, () => router.push(href));
                      }}
                      className="px-2 py-1.5"
                    >
                      <span
                        aria-hidden
                        className={cn("inline-block h-1.5 w-1.5 shrink-0 rounded-full", TONE_CLASSES[toneOf(name)].dot)}
                      />
                      <span className={cn("truncate text-[13px]", active && "font-medium")}>{name}</span>
                      {active && <Check className="ml-auto h-3 w-3 text-[var(--accent)]" />}
                    </CommandItem>
                  );
                })}
              </CommandGroup>
            )}
            {canCreate && (
              <>
                <CommandSeparator />
                <CommandGroup className="px-0">
                  <CommandItem
                    value="__new__"
                    onSelect={() => {
                      setOpen(false);
                      guardLeave("/projects/new", () => router.push("/projects/new"));
                    }}
                    className="px-2 py-1.5 text-[13px] text-[var(--accent)]"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    New project
                  </CommandItem>
                </CommandGroup>
              </>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}

function EnvironmentSwitcher({ project }: { project: string }) {
  const router = useRouter();
  const pathname = usePathname();
  const search = useSearchParams();
  const groups = useEnvGroups(project);
  const [open, setOpen] = useState(false);
  const [showNewEnv, setShowNewEnv] = useState(false);

  type EnvRow = {
    name: string;
    kind: "production" | "preview" | "custom";
    services: number;
    href: string;
  };
  const projectData = useProject(project);
  const addonData = useAddons(project);
  const envs = useMemo<EnvRow[]>(() => {
    const list = groups.data ?? [];
    return list.map((g) => {
      const href = envSwitchHref({
        project,
        pathname: pathname ?? "/",
        search: search?.toString() ?? "",
        env: g.name,
        services: projectData.data?.services,
        environments: projectData.data?.environments,
        addons: addonData.data,
      });
      return {
        name: g.name,
        kind:
          g.kind === "production"
            ? "production"
            : g.kind === "preview"
              ? "preview"
              : "custom",
        services: g.services?.length ?? 0,
        href,
      };
    });
  }, [groups.data, pathname, search, project, projectData.data, addonData.data]);

  const page = resourceFromPath(pathname);
  const currentEnv =
    search?.get("env") ?? (page?.kind === "addon" ? addonPageEnv(project, page.name, addonData.data) : "production");

  // PR context for a preview env: number, branch and a GitHub link, read
  // off the env CRs the project describe already returns.
  const preview = useMemo(() => {
    const d = projectData.data;
    if (!d || currentEnv === "production") return null;
    const env = d.environments.find(
      (e) => envGroupLabel(e) === currentEnv && (e.spec.pullRequest?.number || currentEnv.startsWith("preview-br-")),
    );
    if (!env) return null;
    const pr = env.spec.pullRequest?.number;
    const branch = env.spec.pullRequest?.headRef || env.spec.branch;
    const svc = d.services.find((s) => s.metadata.name === env.spec.service);
    const repo = svc?.spec.repo?.url ?? d.project.spec.defaultRepo?.url;
    return { pr, branch, url: pullRequestUrl(repo, pr), expiresAt: env.spec.ttl?.expiresAt };
  }, [projectData.data, currentEnv]);

  const qc = useQueryClient();
  const canDelete = useCanOnProject(project, Perms.ServicesWrite, currentEnv);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);

  // Migrated from a hand-rolled absolutely-positioned ul with manual
  // outside-click + ESC listeners to the same Popover+Command
  // primitive ProjectPicker uses. Behavioural wins: keyboard arrows,
  // type-to-filter, proper aria roles, focus management, no
  // duplicated outside-click code. The previous "roll-our-own" was
  // a workaround for a popover/cmdk pointer-event quirk that was
  // since fixed upstream; nothing in this dropdown actually needs
  // the synchronous <a href> escape hatch.
  const onPick = (href: string) => {
    setOpen(false);
    guardLeave(href, () => router.replace(href, { scroll: false }));
  };

  return (
    <>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger
          className={cn(
            "inline-flex h-7 items-center gap-1.5 rounded-md px-2 text-sm font-medium transition-colors",
            "text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)] data-[popup-open]:bg-[var(--bg-elevated)] data-[popup-open]:text-[var(--text-primary)] data-[popup-open]:shadow-[var(--shadow-sm)]",
          )}
        >
          <span
            aria-hidden
            className={cn(
              "inline-block h-1.5 w-1.5 rounded-full",
              // Which kind of environment, not its health: green read as
              // "all well" while a production service failed.
              currentEnv === "production"
                ? "bg-[var(--accent)]"
                : currentEnv.startsWith("pr-") || currentEnv.startsWith("preview-")
                  ? "bg-[var(--info)]"
                  : "bg-[var(--text-tertiary)]",
            )}
          />
          <span className="sr-only">
            {currentEnv === "production"
              ? "Production environment:"
              : currentEnv.startsWith("pr-") || currentEnv.startsWith("preview-")
                ? "Preview environment:"
                : "Environment:"}
          </span>
          <span className="truncate max-w-[88px] text-[13px] lg:max-w-[120px] xl:max-w-[160px]">{currentEnv}</span>
          <ChevronDown className="size-3.5 text-[var(--text-tertiary)]" aria-hidden />
        </PopoverTrigger>
        <PopoverContent align="start" className="w-72 gap-0 rounded-md p-0">
          <Command>
            <CommandInput placeholder="Find an env…" className="h-9 text-[13px]" />
            <CommandList className="p-1">
              <CommandEmpty className="py-6 text-sm">No matching environments.</CommandEmpty>
              {envs.length > 0 && (
                <CommandGroup
                  heading="Environments"
                  className="px-0 [&_[cmdk-group-heading]]:px-2 [&_[cmdk-group-heading]]:py-1.5 [&_[cmdk-group-heading]]:text-xs [&_[cmdk-group-heading]]:font-medium [&_[cmdk-group-heading]]:text-[var(--text-tertiary)]"
                >
                  {envs.map((e) => {
                    const active = currentEnv === e.name;
                    return (
                      <CommandItem
                        key={e.name}
                        value={e.name}
                        onSelect={() => onPick(e.href)}
                        className="px-2 py-1.5"
                      >
                        <span
                          className={cn(
                            "inline-block h-1.5 w-1.5 shrink-0 rounded-full",
                            e.kind === "production"
                              ? "bg-[var(--accent)]"
                              : e.kind === "preview"
                                ? "bg-[var(--info)]"
                                : "bg-[var(--text-tertiary)]",
                          )}
                        />
                        <span className="truncate text-[13px]">{e.name}</span>
                        <span className="ml-auto shrink-0 text-xs tabular-nums text-[var(--text-tertiary)]">
                          {e.services} {e.services === 1 ? "service" : "services"}
                        </span>
                        {e.kind === "preview" && (
                          <span className="shrink-0 rounded bg-[var(--info-subtle)] px-1.5 py-0.5 text-2xs font-medium text-[var(--info)]">
                            PR
                          </span>
                        )}
                        {active && <Check className="ml-1 h-3 w-3 shrink-0 text-[var(--accent)]" />}
                      </CommandItem>
                    );
                  })}
                </CommandGroup>
              )}
              <CommandSeparator />
              <CommandGroup className="px-0">
                {currentEnv !== "production" && canDelete && (
                  <CommandItem
                    value="__delete__"
                    onSelect={() => {
                      setOpen(false);
                      setConfirmDelete(true);
                    }}
                    className="px-2 py-1.5 text-[13px] text-[var(--danger)]"
                  >
                    <Trash2 className="size-3.5" aria-hidden />
                    Delete {currentEnv}…
                  </CommandItem>
                )}
                <CommandItem
                  value="__new__"
                  onSelect={() => {
                    setOpen(false);
                    setShowNewEnv(true);
                  }}
                  className="px-2 py-1.5 text-[13px] text-[var(--link)]"
                >
                  <Plus className="size-3.5" aria-hidden />
                  New environment
                </CommandItem>
              </CommandGroup>
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>

      {preview && (
        <span
          className="ml-1 mr-1.5 hidden items-center gap-1 text-xs text-[var(--text-tertiary)] lg:inline-flex"
          title={
            preview.expiresAt
              ? `Preview expires ${new Date(preview.expiresAt).toLocaleString()}`
              : undefined
          }
        >
          {preview.pr ? (
            <GitPullRequest className="h-3 w-3" aria-hidden />
          ) : (
            <GitBranch className="h-3 w-3" aria-hidden />
          )}
          {!preview.pr ? null : preview.url ? (
            <a
              href={preview.url}
              target="_blank"
              rel="noreferrer"
              className="text-[var(--accent)] hover:underline"
            >
              #{preview.pr}
            </a>
          ) : (
            <span>#{preview.pr}</span>
          )}
          {preview.branch && <span className="max-w-[160px] truncate font-mono">{preview.branch}</span>}
        </span>
      )}

      <ConfirmDialog
        open={confirmDelete}
        title={`Delete environment ${currentEnv}`}
        body={
          <>
            {preview ? "Deletes" : "Stops"} every service, environment and env-scoped addon in{" "}
            <span className="font-mono text-[var(--text-primary)]">{currentEnv}</span>
            {preview
              ? `, including the data in its own databases. A new push to the ${preview.pr ? "PR" : "branch"} can create the preview again.`
              : (
                <>
                  . They wait in the recycle bin with their data until it purges them, and the project&apos;s{" "}
                  <Link href={`/projects/${encodeURIComponent(project)}/settings#trash`} className="text-[var(--link)] hover:underline">
                    Recycle bin
                  </Link>{" "}
                  can restore them.
                </>
              )}{" "}
            Production is not touched.
          </>
        }
        typeToConfirm={currentEnv}
        confirmLabel="Delete environment"
        pending={deleting}
        onCancel={() => setConfirmDelete(false)}
        onConfirm={async () => {
          const name = currentEnv;
          setDeleting(true);
          try {
            const inBin = await deleteEnvGroup(project, name);
            toast.success(inBin ? `Environment ${name} moved to the recycle bin` : `Environment ${name} deleted`);
            setConfirmDelete(false);
            qc.invalidateQueries({ queryKey: envGroupsQueryKey(project) });
            qc.invalidateQueries({ queryKey: ["projects", project] });
            // The page open may belong to the deleted environment.
            router.replace(projectCanvasHref(project), { scroll: false });
          } catch (err) {
            toastError(err, "Failed to delete environment");
          } finally {
            setDeleting(false);
          }
        }}
      />

      <NewEnvironmentDialog
        project={project}
        open={showNewEnv}
        onClose={() => setShowNewEnv(false)}
        onCreated={(name) => {
          // The new env's copies aren't listed yet; its canvas is where they
          // all show up.
          const href = projectCanvasHref(project, name);
          guardLeave(href, () => router.push(href));
        }}
      />
    </>
  );
}

function UserMenu() {
  const singleKeys = useSingleKeyShortcuts();
  const { data: session } = useSession();
  const signOut = useSignOut();
  const user = session?.user;
  const initial = (user?.name?.[0] ?? user?.email?.[0] ?? "U").toUpperCase();
  const perms = session?.session.permissions ?? [];
  const canAdmin = perms.includes("user:write");
  // Controlled so a row click closes it: client-side navigation keeps
  // TopNav mounted, so an uncontrolled popover stayed open on the new page.
  const [open, setOpen] = useState(false);
  const close = () => setOpen(false);

  // Popover (not DropdownMenu) — base-ui's Menu primitive was the only
  // thing in the app using that API surface; it had a hydration/portal
  // edge case that rendered the Next.js "This page couldn't load"
  // splash on first open. ServersPopover uses Popover successfully on
  // every page so we mirror that pattern here. Each row is a plain
  // <Link> or <button>, no special focus-trap logic — the popover
  // closes via outside-click.
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        aria-label="Account menu"
        className="ml-0.5 inline-flex size-8 items-center justify-center rounded-full focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus)]"
      >
        <Avatar className="size-7">
          {user?.image && <AvatarImage src={user.image} alt={user.name ?? ""} />}
          <AvatarFallback className="bg-[var(--bg-tertiary)] text-xs font-medium text-[var(--text-secondary)]">
            {initial}
          </AvatarFallback>
        </Avatar>
      </PopoverTrigger>
      {/* Personal-scope rows plus one way into /settings; cluster-wide
          knobs live on /settings, not here. */}
      <PopoverContent align="end" className="w-60 gap-0 p-1">
        <div className="mb-1 border-b border-[var(--border-subtle)] px-2 pt-1 pb-2">
          <p className="truncate text-sm font-medium">{user?.name ?? "User"}</p>
          {user?.email && (
            <p className="truncate text-xs text-[var(--text-tertiary)]">{user.email}</p>
          )}
        </div>
        <MenuRow href="/settings/profile" icon={UserIcon} onNavigate={close}>Profile</MenuRow>
        <MenuRow href="/settings/tokens" icon={KeyRound} onNavigate={close}>API tokens</MenuRow>
        <div className="my-1 h-px bg-[var(--border-subtle)]" />
        <MenuRow href="/settings" icon={Settings} onNavigate={close}>Settings</MenuRow>
        {canAdmin && <MenuRow href="/settings/users" icon={Users} onNavigate={close}>Users &amp; groups</MenuRow>}
        <div className="my-1 h-px bg-[var(--border-subtle)]" />
        <button
          type="button"
          onClick={() => {
            close();
            openShortcutsHelp();
          }}
          className="flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-sm text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <Keyboard className="size-4" aria-hidden />
          <span className="flex-1">Keyboard shortcuts</span>
          {singleKeys && <Kbd>?</Kbd>}
        </button>
        <ThemeRow />
        <div className="my-1 h-px bg-[var(--border-subtle)]" />
        <button
          type="button"
          onClick={() => signOut()}
          className="flex w-full items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-sm text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
        >
          <LogOut className="size-4" aria-hidden />
          Sign out
        </button>
      </PopoverContent>
    </Popover>
  );
}

// MenuRow is a Link with the same hover affordance as a DropdownMenuItem,
// but it doesn't depend on base-ui's Menu primitive.
function MenuRow({
  href,
  icon: Icon,
  onNavigate,
  children,
}: {
  href: string;
  icon: React.ComponentType<{ className?: string }>;
  onNavigate: () => void;
  children: React.ReactNode;
}) {
  return (
    <Link
      href={href}
      onClick={onNavigate}
      className="flex items-center gap-2.5 rounded-md px-2 py-1.5 text-sm text-[var(--text-secondary)] hover:bg-[var(--bg-tertiary)] hover:text-[var(--text-primary)]"
    >
      <Icon className="size-4" aria-hidden />
      {children}
    </Link>
  );
}

// ThemeRow: a three-way theme choice inside the account menu, so phones
// (where the bar's theme button is hidden) can still switch.
function ThemeRow() {
  const { theme, setTheme } = useTheme();
  const options = [
    { value: "light", label: "Light", Icon: Sun },
    { value: "dark", label: "Dark", Icon: Moon },
    { value: "system", label: "System", Icon: Monitor },
  ] as const;
  return (
    <div className="flex items-center justify-between gap-2 px-2 py-1">
      <span className="text-sm text-[var(--text-secondary)]">Theme</span>
      <div role="radiogroup" aria-label="Theme" className="flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-secondary)] p-0.5">
        {options.map(({ value, label, Icon }) => (
          <button
            key={value}
            type="button"
            role="radio"
            aria-checked={theme === value}
            aria-label={label}
            title={label}
            onClick={() => setTheme(value)}
            className="inline-flex size-6 items-center justify-center rounded text-[var(--text-tertiary)] hover:text-[var(--text-primary)] aria-checked:bg-[var(--bg-elevated)] aria-checked:text-[var(--text-primary)] aria-checked:shadow-[var(--shadow-sm)]"
          >
            <Icon className="size-3.5" aria-hidden />
          </button>
        ))}
      </div>
    </div>
  );
}

