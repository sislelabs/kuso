// fillCommand puts the real names into a remediation the server wrote for
// any service ("kuso project service set <project> <service> …"), so what
// is copied runs as it is.
export function fillCommand(fix: string, project: string, service: string): string {
  return fix.replaceAll("<project>", project).replaceAll("<service>", service);
}
