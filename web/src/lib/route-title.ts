import { SETTINGS_NAV } from "@/components/settings/nav";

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
    const item = SETTINGS_NAV.find((it) => it.href === path);
    return item ? join(item.title, "Settings") : null;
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
