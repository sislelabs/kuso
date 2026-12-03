// Section names as the settings nav shows them. Copied rather than imported:
// the nav carries icons and permissions every page would then load. The test
// keeps the two equal.
export const SETTINGS_TITLES: Record<string, string> = {
  "/settings/config": "Cluster config",
  "/settings/nodes": "Nodes",
  "/settings/database": "Shared database",
  "/settings/instance-secrets": "Instance secrets",
  "/settings/builds": "Builds",
  "/settings/sessions": "Sessions",
  "/settings/production-access": "Production access",
  "/settings/backups": "Backups",
  "/settings/updates": "Updates",
  "/settings/usage": "Usage & cost",
  "/settings/health": "Health",
  "/settings/trash": "Recycle bin",
  "/settings/vulnerabilities": "Vulnerabilities",
  "/settings/users": "Users",
  "/settings/groups": "Groups",
  "/settings/activity": "Activity",
  "/settings/github": "GitHub App",
  "/settings/notifications": "Notifications",
  "/settings/alerts": "Alert rules",
  "/settings/drains": "Log & metrics drains",
  "/settings/incident-agent": "Incident agent",
  "/settings/import": "Import from Coolify",
  "/settings/import-compose": "Import docker-compose",
  "/settings/profile": "Profile",
  "/settings/tokens": "API tokens",
};

const STATIC: Record<string, string> = {
  "/": "",
  "/projects": "Projects",
  "/projects/new": "New project",
  "/insights": "Insights",
  "/marketplace": "Marketplace",
  "/welcome": "Welcome",
  "/awaiting-access": "Awaiting access",
  "/login": "Sign in",
  "/github/installed": "GitHub App installed",
  "/r": "Shared review",
  "/settings": "Settings",
  "/settings/roles": "Roles · Settings",
};

function decode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

// Titles read most specific first, so a narrow browser tab still shows the
// part that tells it apart. `open` is the service or addon peek on the
// project page. Null means no route here knows this path.
export function routeTitle(pathname: string, open?: string | null): string | null {
  const path = pathname.replace(/\/+$/, "") || "/";
  const join = (...parts: string[]) => [...parts.filter(Boolean), "kuso"].join(" · ");
  const known = STATIC[path];
  if (known !== undefined) return join(known);

  const [root, a, b, c, ...rest] = path.slice(1).split("/").map(decode);
  if (rest.length > 0) return null;
  if (root === "settings") {
    const title = SETTINGS_TITLES[path];
    return title ? join(title, "Settings") : null;
  }
  if (root === "invite" && a && !b) return join("Accept invite");
  if (root !== "projects" || !a) return null;
  // Placeholder segment of the prerendered export, before hydration.
  const project = a === "_" ? "Project" : a;
  if (!b) return join(open ? shortName(project, open) : "", project);
  if (b === "settings" && !c) return join("Settings", project);
  if (b === "services" && c === "new") return join("New service", project);
  if ((b === "services" || b === "addons") && c) return join(shortName(project, c), project);
  return null;
}

// Links carry both the short and the "<project>-" resource name.
function shortName(project: string, name: string): string {
  return name.startsWith(`${project}-`) ? name.slice(project.length + 1) : name;
}
