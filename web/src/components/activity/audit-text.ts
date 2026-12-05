// Audit rows are written for operators reading the database: dotted
// action ids, raw user ids, CR names in parentheses. These helpers turn
// them into what a person reads in the UI; the stripped internals stay
// available as "details".

const ACTION_LABELS: Record<string, string> = {
  login: "Signed in",
  "backup.adopt": "Adopted a backup",
  "backup.keys_export": "Exported backup keys",
  "backup.keys_import": "Imported backup keys",
  "backup.scoped_credential": "Issued a backup credential",
  "backup.state_download": "Downloaded control-plane state",
  "buildkit.tls": "Rotated the build TLS certificates",
  "controlplane.restore_state": "Restored control-plane state",
  "environment.branch": "Changed an environment's branch",
  "github.configure": "Configured the GitHub App",
  "github.manifest_created": "Created the GitHub App",
  "import.coolify": "Imported from Coolify",
  "incidentagent.cc_credentials": "Changed the incident agent's credentials",
  "incidentagent.config": "Changed the incident agent",
  "incidentagent.discord": "Changed the incident agent's Discord",
  "node.join": "Joined a node",
  "node.labels": "Changed node labels",
  "project.apply": "Applied project config",
  "project.configAsCode.push": "Pushed project config to the repo",
  "project.env_isolation": "Changed environment isolation",
  "registry.credentials_mint": "Issued registry credentials",
  "registry.probe": "Checked a registry",
  "service.applyChanges": "Applied staged changes",
  "service.securityContext": "Changed a service's security context",
  "service.setEnv": "Changed variables",
  "settings.auth": "Changed sign-in settings",
  "settings.build": "Changed build settings",
  "settings.network": "Changed network settings",
  "settings.session": "Changed session settings",
  "sharedsecret.set": "Set a shared secret",
  "sharedsecret.unset": "Removed a shared secret",
  "vulns.settings.set": "Changed vulnerability settings",
  "addon.password_rotate": "Rotated a database password",
  "addon.reattach": "Reattached a database",
  "addon.restore_drill": "Ran a restore drill",
  "addon.s3_revoke": "Revoked S3 credentials",
  "addon.s3_rotate": "Rotated S3 credentials",
  "envgroup.create": "Created an environment group",
  "environment.create": "Created an environment",
  deploy: "Deployed",
  "deploy.rolled": "Rolled out",
  migrate: "Ran a migration",
  "addon.backup_download": "Downloaded a backup",
  "addon.backup_run": "Started a backup",
  "addon.create": "Created a database",
  "addon.delete": "Deleted a database",
  "addon.pitr_disable": "Turned off point-in-time recovery",
  "addon.pitr_enable": "Turned on point-in-time recovery",
  "addon.pitr_restore": "Started a point-in-time restore",
  "addon.pitr_restore_done": "Finished a point-in-time restore",
  "addon.pitr_restore_failed": "Point-in-time restore failed",
  "addon.portforward": "Opened a port-forward",
  "addon.public_tcp_disable": "Closed the public port",
  "addon.public_tcp_enable": "Opened a public port",
  "addon.restore": "Restored a backup",
  "addon.secret_read": "Revealed database credentials",
  "addon.sql_query": "Ran a SQL query",
  "addon.sql_write": "Ran a SQL write",
  "volume.backup_download": "Downloaded a volume backup",
  "volume.backup_run": "Started a volume backup",
  "volume.restore": "Restored a volume",
  "backup.settings": "Changed backup settings",
  "build.retry_release": "Retried the release step",
  "build.rollback": "Rolled back",
  "controlplane.restore": "Restored the control plane",
  "cron.delete": "Deleted a cron job",
  "deployhook.disable": "Disabled the deploy hook",
  "deployhook.enable": "Enabled the deploy hook",
  "deployhook.rotate": "Rotated the deploy hook",
  "envgroup.delete": "Deleted an environment group",
  "environment.delete": "Deleted an environment",
  "environment.domains": "Changed domains",
  "group.delete": "Deleted a group",
  "group.instance-role.update": "Changed a group's role",
  "group.member.remove": "Removed a group member",
  "incident.approve": "Approved an incident fix",
  "incident.feedback": "Left incident feedback",
  "incident.reject": "Rejected an incident fix",
  "incident.resolve": "Resolved an incident",
  "instancepg.disable": "Disabled the shared Postgres",
  "node.bootstrap.joined": "Joined a node",
  "node.bootstrap.mint": "Created a node join token",
  "node.bootstrap.revoke": "Revoked a node join token",
  "node.cleanup": "Cleaned up a node",
  "node.patch": "Changed a node",
  "node.remove": "Removed a node",
  "node.uncordon": "Uncordoned a node",
  "node.updates-applied": "Applied node updates",
  "orphan.delete": "Deleted an orphaned resource",
  "project.delete": "Deleted a project",
  "project.export": "Exported a project",
  "project.grant.add": "Granted project access",
  "project.grant.remove": "Removed project access",
  "project.start": "Started a project",
  "project.stop": "Stopped a project",
  "registry.login": "Signed in to a registry",
  "registry.logout": "Signed out of a registry",
  "role.create": "Created a role",
  "role.delete": "Deleted a role",
  "role.update": "Changed a role",
  "run.cancel": "Cancelled a run",
  "run.create": "Started a run",
  "run.delete": "Deleted a run",
  "secret.set": "Set a secret",
  "secret.unset": "Removed a secret",
  "revision.revert": "Rolled back",
  "revision.undo": "Undid a change",
  "service.create": "Created the service",
  "service.delete": "Deleted a service",
  "service.restart": "Restarted",
  "service.shell": "Opened a shell",
  "service.start": "Started",
  "service.stop": "Stopped",
  "service.terminal": "Opened a terminal",
  "system.update": "Updated kuso",
  "user.deactivate": "Deactivated a user",
  "user.delete": "Deleted a user",
  "user.instance-role.update": "Changed a user's role",
  "user.password.change": "Changed a user's password",
  "user.password.change.self": "Changed their password",
  "user.role.change": "Changed a user's role",
  "user.update": "Updated a user",
  "service.env.set": "Set a variable",
  "service.env.unset": "Removed a variable",
  "service.addons.set": "Changed which databases a service uses",
  "service.shared_vars.set": "Changed a service's shared variables",
  "addon.placement.set": "Changed where a database runs",
  "addon.password_repair": "Repaired a database password",
  "error.resolve": "Resolved an error",
  "need.dismiss": "Dismissed an item that needs attention",
  "need.undismiss": "Showed a dismissed item again",
  "vulns.scan": "Started a vulnerability scan",
  "staged.set": "Staged a change",
  "staged.delete": "Discarded staged changes",
  "build.start": "Started a build",
  "api PUT /api/projects/{project}/staged/{service}": "Staged a change",
  "api DELETE /api/projects/{project}/staged/{service}": "Discarded staged changes",
};

const PAST: Partial<Record<string, string>> = {
  add: "Added",
  approve: "Approved",
  cancel: "Cancelled",
  create: "Created",
  delete: "Deleted",
  disable: "Disabled",
  enable: "Enabled",
  export: "Exported",
  import: "Imported",
  issue: "Issued",
  mint: "Issued",
  purge: "Purged",
  read: "Read",
  remove: "Removed",
  reset: "Reset",
  restore: "Restored",
  revoke: "Revoked",
  restart: "Restarted",
  rotate: "Rotated",
  run: "Ran",
  set: "Set",
  start: "Started",
  stop: "Stopped",
  test: "Tested",
  unset: "Removed",
  update: "Changed",
};

// auditActionLabel names an action for people. Unknown ids still read as
// words ("foo.bar_baz" → "Foo bar baz") rather than as an identifier.
export function auditActionLabel(action: string | undefined): string {
  const a = (action ?? "").trim();
  if (!a) return "Event";
  const known = ACTION_LABELS[a];
  if (known) return known;
  const route = routeActionLabel(a);
  if (route) return route;
  const words = a
    .replace(/([a-z])([A-Z])/g, "$1 $2")
    .replace(/[._-]+/g, " ")
    .trim()
    .toLowerCase()
    .split(" ");
  // "token.revoke" → "Revoked a token", "project.env.delete" → "Deleted a project env".
  const verb = PAST[words[words.length - 1]];
  if (verb && words.length > 1) {
    const noun = words.slice(0, -1).join(" ");
    return `${verb} ${/s$/.test(noun) ? "" : /^[aeiou]/.test(noun) && !/^us/.test(noun) ? "an " : "a "}${noun}`;
  }
  const text = words.join(" ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

const ROUTE_NOUNS: Partial<Record<string, string>> = {
  env: "variables",
  "env-vars": "variables",
  envs: "variables",
  staged: "staged changes",
  addons: "databases",
  crons: "cron jobs",
  healthcheck: "health check",
};

const ROUTE_VERB: Partial<Record<string, string>> = {
  PUT: "Changed",
  PATCH: "Changed",
  DELETE: "Removed",
};

function articled(noun: string): string {
  return `${/^[aeiou]/.test(noun) ? "an" : "a"} ${noun}`;
}

// The server names a change no handler described by its route
// ("api PUT /api/projects/{project}/services/{service}/env"); this reads
// the method and the last fixed path segment as a sentence, so new routes
// get a plain title without a table entry each.
function routeActionLabel(action: string): string | null {
  const m = /^api (GET|POST|PUT|PATCH|DELETE) (\/\S*)$/i.exec(action);
  if (!m) return null;
  const method = m[1].toUpperCase();
  const segs = m[2].split("/").filter((s) => s && s !== "api");
  const isParam = (s: string) => s.startsWith("{");
  let i = segs.length - 1;
  while (i >= 0 && isParam(segs[i])) i--;
  if (i < 0) return null;
  const word = segs[i];
  const named = isParam(segs[segs.length - 1]);
  const mapped = ROUTE_NOUNS[word];
  const plural = mapped ?? word.replace(/[-_]+/g, " ").toLowerCase();
  const one = plural.endsWith("ies") ? `${plural.slice(0, -3)}y` : plural.replace(/(?<![su])s$/, "");
  const isCollection = plural !== one;
  if (method === "POST" && !named) {
    if (isCollection) return `Created ${articled(one)}`;
    return PAST[plural] ?? `Ran ${plural}`;
  }
  const verb = method === "DELETE" && named && isCollection ? "Deleted" : (ROUTE_VERB[method] ?? "Changed");
  return `${verb} ${named && isCollection && !mapped ? articled(one) : plural}`;
}

// Reads, config edits and routine runs are the bulk of the log; warning
// colour is kept for what removes something, undoes something or failed.
const NOTABLE = /(delete|remove|revoke|purge|unset|reject|deactivate|disable|stop|rollback|restore|fail)/i;

export function auditIsNotable(action: string | undefined): boolean {
  return NOTABLE.test(action ?? "");
}

export interface AuditMessage {
  text: string;
  details: string[];
}

const HEX_ID = /\b[0-9a-f]{16,}\b/;
// Parentheticals that only matter to operators: key=value pairs or a
// kube object name.
const INTERNAL_PAREN = /\s*\(((?:env CR|deployment|container|pod)\b[^()]*|[^()]*=[^()]*)\)/g;

// humanizeAuditMessage rewrites a stored audit message for display:
// user ids become names, internal parentheticals and job/hash tags move
// to details, and messages that only repeat the action id are dropped.
export function humanizeAuditMessage(
  action: string | undefined,
  message: string | undefined,
  nameOf: (id: string) => string | null,
): AuditMessage {
  let text = (message ?? "").trim();
  const details: string[] = [];
  if (!text) return { text, details };

  // Route rows carry "PUT /api/…" as their message; the title says it.
  if (/^[A-Z]+ \/api\//.test(text)) return { text: "", details: [text] };

  // A settings save's revision summary is the internal "patch".
  text = text.replace(/\b(\w+) change "patch"/, (_m, kind: string) => (kind === "service" ? "a settings change" : `a ${kind} change`));
  text = text.replace(/\s*\((revision [^()]+)\)/, (_m, rev: string) => {
    details.push(rev);
    return "";
  });

  // Some writers just echo the action ("deployhook.enable for a/b").
  if (action && text.startsWith(`${action} `)) text = text.slice(action.length).replace(/^\s*for\s+/, "");

  text = text.replace(/^\[(sha256:[0-9a-f]+)\]\s*/, (_m, h: string) => {
    details.push(h);
    return "";
  });
  text = text.replace(INTERNAL_PAREN, (_m, inner: string) => {
    details.push(inner.trim());
    return "";
  });
  text = text.replace(/\s+(job=\S+)/g, (_m, tag: string) => {
    details.push(tag);
    return "";
  });
  text = text.replace(/\buser id=([0-9a-f]+)/g, (_m, id: string) => {
    const name = nameOf(id);
    if (!name) details.push(`user id=${id}`);
    return name ?? `user ${id.slice(0, 8)}…`;
  });
  text = text.replace(/\bkey="([^"]*)"/g, "$1").replace(/\s+env=""/g, "");
  text = text.replace(/\benv="([^"]+)"/g, "in $1");

  return { text: text.replace(/\s{2,}/g, " ").trim(), details };
}

// looksLikeUserId reports whether an actor value is an opaque id rather
// than a name, so callers can avoid printing it.
export function looksLikeUserId(id: string): boolean {
  return HEX_ID.test(id);
}
