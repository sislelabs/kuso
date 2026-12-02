// A ${{ }} reference that won't resolve, found before it is deployed. The
// server accepts an unknown name (the addon may still be provisioning) and
// the pod then can't start.
const ANY_REF = /\$\{\{[^}]*\}\}/;
const REF = /^\$\{\{\s*([A-Za-z0-9_-]+)\.([A-Z_][A-Z0-9_]*)\s*\}\}$/;

export interface RefNames {
  services: ReadonlySet<string>;
  addons: ReadonlySet<string>;
  // Keys a service reference resolves.
  serviceKeys: ReadonlySet<string>;
}

export function refIssue(value: string, names: RefNames | undefined): string | null {
  if (!names || !ANY_REF.test(value)) return null;
  const m = REF.exec(value.trim());
  if (!m) return "A ${{ }} reference has to be the whole value, like ${{ db.DATABASE_URL }}.";
  const [, name, key] = m;
  if (names.addons.has(name)) return null;
  if (names.services.has(name)) {
    return names.serviceKeys.has(key) ? null : `${name} is a service and has no ${key}. It offers ${[...names.serviceKeys].join(", ")}.`;
  }
  return `No service or database here is called ${name}. The new version won't start until one is.`;
}
